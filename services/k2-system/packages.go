package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

// Only the reviewed transaction ID crosses the control socket. The worker
// independently selects its feed, keys, executable and package arguments.
type packageChange struct {
	Name      string `json:"name"`
	Installed string `json:"installed"`
	Version   string `json:"version"`
	Notes     string `json:"notes,omitempty"`
}
type packageState struct {
	Releases     []packageRelease `json:"releases,omitempty"`
	ID           string           `json:"package_id,omitempty"`
	Packages     []packageChange  `json:"packages,omitempty"`
	Updating     bool             `json:"package_updating"`
	AutomaticJob bool             `json:"automatic_job,omitempty"`
	Automatic    bool             `json:"automatic"`
	Job          string           `json:"package_job,omitempty"`
	Result       string           `json:"package_result,omitempty"`
	Checked      int64            `json:"checked,omitempty"`
}
type startPackages struct {
	ID string `json:"package_id"`
}
type automaticPackages struct {
	Enabled *bool `json:"enabled"`
}

func (p *platform) packageDir() string { return filepath.Join(p.runtime, "packages") }
func (p *platform) autoFile() string {
	return filepath.Join(p.etc, "k2-unlocked", "automatic-packages")
}
func (p *platform) automaticPackages() bool {
	b, err := os.ReadFile(p.autoFile())
	return err == nil && string(b) == "on\n"
}

var packageBusy = operationError{"busy", "A package operation is already in progress."}

func (p *platform) packageLock() (*os.File, error) {
	if err := os.MkdirAll(p.packageDir(), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(p.packageDir(), "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, packageBusy
		}
		return nil, err
	}
	return f, nil
}
func (p *platform) readPackages() (packageState, error) {
	var state packageState
	b, err := os.ReadFile(filepath.Join(p.packageDir(), "state.json"))
	if err == nil {
		err = json.Unmarshal(b, &state)
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	state.Automatic = p.automaticPackages()
	return state, err
}
func (p *platform) savePackages(s packageState) error {
	root, err := os.OpenRoot(p.packageDir())
	if err != nil {
		return err
	}
	defer root.Close()
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return bootfile.Publish(root, "state.json", b, 0600, true)
}
func (p *platform) packageStatus(_ context.Context) (any, error) {
	return p.currentPackages()
}
func (p *platform) currentPackages() (packageState, error) {
	s, err := p.readPackages()
	if err != nil || !s.Updating {
		return s, err
	}
	// A new daemon can distinguish a surviving worker from an interrupted job.
	f, err := p.packageLock()
	if errors.Is(err, packageBusy) {
		return s, nil
	}
	if err != nil {
		return packageState{}, err
	}
	defer f.Close()
	s, err = p.readPackages()
	if err == nil && s.Updating {
		s.Updating = false
		s.AutomaticJob = false
		s.Result = "Package update interrupted. Check the printer before trying again."
		s.Packages = nil
		s.Releases = nil
		s.ID = ""
		err = p.savePackages(s)
	}
	return s, err
}
func (p *platform) setPackageAutomatic(_ context.Context, a automaticPackages) (any, error) {
	if a.Enabled == nil {
		return nil, operationError{"invalid_params", "Choose whether to update packages automatically."}
	}
	lock, err := p.packageLock()
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	path := p.autoFile()
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	value := "off\n"
	if *a.Enabled {
		value = "on\n"
	}
	if err = bootfile.Publish(root, filepath.Base(path), []byte(value), 0600, true); err != nil {
		return nil, err
	}
	return p.readPackages()
}

type updateHTTPError struct {
	file   string
	status int
}

func (e updateHTTPError) Error() string {
	return fmt.Sprintf("%s returned HTTP %d", e.file, e.status)
}

// Only show known resource names and status codes. Transport errors may contain URLs.
func updateCheckError(kind string, err error) operationError {
	var response updateHTTPError
	var network *url.Error
	operation := "update"
	if kind == "Firmware" {
		operation = "upgrade"
	}
	message := "Could not verify the " + strings.ToLower(kind) + " " + operation + "."
	switch {
	case errors.As(err, &response):
		if response.status == 404 {
			message = fmt.Sprintf("%s %ss unavailable (HTTP 404)\n%s was not found", kind, operation, response.file)
		} else {
			message = fmt.Sprintf("%s %ss unavailable (HTTP %d)\n%s", kind, operation, response.status, response.file)
		}
	case errors.As(err, &network):
		message = "Could not reach the " + strings.ToLower(kind) + " " + operation + " server. Check your connection."
	}
	return operationError{"check_failed", message}
}

func (p *platform) checkPackages(ctx context.Context) (any, error) {
	f, err := p.packageLock()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	url, err := p.feed()
	if err != nil {
		return nil, updateCheckError("Package", err)
	}
	changes, index, err := p.packagePlan(ctx, url)
	if err != nil {
		return nil, updateCheckError("Package", err)
	}
	s := packageState{Packages: changes, Automatic: p.automaticPackages(), Checked: time.Now().Unix()}
	if len(changes) > 0 {
		data, _ := json.Marshal(changes)
		s.ID = fmt.Sprintf("%x", sha256.Sum256(append(index, data...)))
		s.addReleaseNotes(ctx, url, index, p.packageDir())
	}
	return s, p.savePackages(s)
}

func (p *platform) startPackages(ctx context.Context, a startPackages) (any, error) {
	return p.beginPackages(ctx, a, false)
}

func (p *platform) beginPackages(ctx context.Context, a startPackages, automatic bool) (any, error) {
	lock, err := p.packageLock()
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	s, err := p.readPackages()
	if err != nil {
		return nil, err
	}
	if a.ID == "" || a.ID != s.ID || len(s.Packages) == 0 || s.Updating {
		return nil, operationError{"stale", "Package updates changed. Check again."}
	}
	if p.activeHardwareDraft() != nil {
		return nil, operationError{"busy", "Finish or discard pending hardware changes before updating."}
	}
	if automatic && !p.automaticPackageReady(ctx) {
		return nil, operationError{"printer_busy", "Wait for the printer to become idle before updating automatically."}
	}
	if _, err := p.prepareUpdate(ctx, false); err != nil {
		return nil, err
	}
	s.Updating = true
	s.AutomaticJob = automatic
	s.Job = rand.Text()
	s.Result = ""
	if err = p.savePackages(s); err != nil {
		return nil, err
	}
	// The inherited flock survives the OpenRC restart of k2-system. Do not
	// inherit the control socket, logger pipes, session or request deadline.
	args := []string{"-package-worker", "-runtime", p.runtime, "-etc", p.etc, "-mount", p.mount, "-udisk-device", p.device, "-moonraker", p.moonraker}
	cmd := exec.Command("/proc/self/exe", append(args, p.updateSettings().args()...)...)
	cmd.ExtraFiles = []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		s.Updating = false
		s.AutomaticJob = false
		s.Result = "Could not start the package update."
		return nil, errors.Join(err, p.savePackages(s))
	}
	go func() { _ = cmd.Wait() }()
	return s, nil
}
func updateIdle(s printerStatus) bool {
	return idle(s) && s.Status.PrintStats.State != "error" && s.Status.Motor.Ready && !s.Status.Motor.Homing
}

func (p *platform) packageWorker() error {
	lock := os.NewFile(3, "package-lock")
	if lock == nil {
		return errors.New("missing package lock")
	}
	defer lock.Close()
	info, err := lock.Stat()
	expected, e := os.Stat(filepath.Join(p.packageDir(), "lock"))
	if err != nil || e != nil || !os.SameFile(info, expected) || syscall.Flock(3, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errors.New("invalid package lock")
	}
	syscall.CloseOnExec(3)
	s, err := p.readPackages()
	if err != nil || !s.Updating || s.ID == "" {
		return errors.New("no pending transaction")
	}
	return p.savePackages(finishPackageWork(s, p.applyPackages(s)))
}

func finishPackageWork(s packageState, result string) packageState {
	deferred := s.AutomaticJob && result == packageUpdateBusy
	s.Updating = false
	s.AutomaticJob = false
	if deferred {
		// No APK writes occurred. Preserve the reviewed plan for the next
		// ordinary scheduler tick, including the existing index and identity.
		s.Job, s.Result = "", ""
		return s
	}
	s.Result = result
	s.Packages = nil
	s.Releases = nil
	s.ID = ""
	return s
}

// Discovery is independent of installation. A busy printer retries a
// pending automatic update later without refreshing the index every minute.
func (p *platform) packageSchedule(ctx context.Context) {
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		timer.Reset(5 * time.Minute)
		if _, err := os.Stat(p.repoFile()); err != nil {
			continue
		}
		p.packageTick(ctx)
	}
}
func (p *platform) packageTick(ctx context.Context) {
	s, err := p.currentPackages()
	if err != nil {
		return
	}

	if s.Updating {
		return
	}
	if time.Since(time.Unix(s.Checked, 0)) >= 24*time.Hour {
		check, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		if _, err = p.checkPackages(check); err != nil {
			return
		}
		s, err = p.readPackages()
	}
	if err == nil && s.Automatic && s.ID != "" && s.Result == "" && p.change.TryLock() {
		defer p.change.Unlock()
		if !p.automaticPackages() {
			return
		}
		_, _ = p.beginPackages(ctx, startPackages{ID: s.ID}, true)
	}
}

// OpenRC hooks run directly. Refuse conflicting API commands during their work.
func (p *platform) outsidePackageUpdate(run method) method {
	return func(ctx context.Context, data json.RawMessage) (any, *control.APIError) {
		state, err := p.currentPackages()
		if err != nil || state.Updating || p.firmware.active() {
			return nil, apiError("busy", "Wait for the current software operation to finish.")
		}
		return run(ctx, data)
	}
}
