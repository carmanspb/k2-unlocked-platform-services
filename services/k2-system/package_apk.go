package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/command"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const indexName = "Packages.adb"

var changeLine = regexp.MustCompile(`^\( *([0-9]+)/ *([0-9]+)\) (Installing|Upgrading) ([a-z0-9][a-z0-9._+-]*) \((?:([a-zA-Z0-9._+~-]+) -> )?([a-zA-Z0-9._+~-]+)\)$`)

// apk-tools 3 emits one numbered line per solver action. Reject removals,
// downgrades, unrelated packages and unrecognised or incomplete output.
func parseChanges(output []byte, allowed map[string]string) ([]packageChange, error) {
	var changes []packageChange
	total := 0
	invalid := errors.New("unsupported APK transaction")
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if !strings.HasPrefix(lines[len(lines)-1], "OK:") {
		return nil, invalid
	}
	for _, line := range lines[:len(lines)-1] {
		m := changeLine.FindStringSubmatch(line)
		if m == nil {
			return nil, invalid
		}
		i, _ := strconv.Atoi(m[1])
		n, _ := strconv.Atoi(m[2])
		if allowed[m[4]] != m[6] || i != len(changes)+1 || n < i || n > 96 || i > 1 && n != total ||
			(m[3] == "Installing") != (m[5] == "") ||
			len(m[4]) > 128 || len(m[5]) > 128 || len(m[6]) > 128 {
			return nil, invalid
		}
		total = n
		changes = append(changes, packageChange{Name: m[4], Installed: m[5], Version: m[6]})
	}
	if len(changes) != total {
		return nil, invalid
	}
	return changes, nil
}
func (p *platform) repoFile() string { return filepath.Join(p.etc, "apk/k2-unlocked.repositories") }
func (p *platform) feed() (string, error) {
	raw, err := os.ReadFile(p.repoFile())
	settings := p.updateSettings()
	channel, suffix := settings.installedFeed(strings.TrimSpace(string(raw)))
	if err != nil || channel == "" {
		return "", errors.New("invalid K2 feed")
	}
	return settings.apkURL(channel) + suffix, nil
}
func download(ctx context.Context, url, dest string, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return updateHTTPError{filepath.Base(req.URL.Path), resp.StatusCode}
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, limit+1))
	if closeErr := f.Close(); err != nil || closeErr != nil || n == 0 || n > limit {
		return errors.New("invalid feed file")
	}
	return nil
}
func (p *platform) apk(ctx context.Context, dir string, args ...string) ([]byte, error) {
	opts := []string{"--no-network", "--no-cache", "--no-progress", "--repositories-file", "/dev/null", "--keys-dir", filepath.Join(p.packageDir(), "keys"), "--repository", filepath.Join(dir, indexName)}
	return command.Run(ctx, 128<<10, "/sbin/apk", append(opts, args...)...)
}

// Each signed K2 feed publishes a single version per package. Only K2
// packages are explicit targets. Follow named dependencies to check the
// solver output without adding unrelated feed entries to APK's world.
type feedPackage struct {
	Name    string
	Version string
	Depends []string
}

var apkName = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]*$`)

func packageTargets(index []byte) ([]string, map[string]string, error) {
	var entries []feedPackage
	if err := json.Unmarshal(index, &entries); err != nil {
		return nil, nil, err
	}
	byName := make(map[string]feedPackage)
	var targets []string
	for _, entry := range entries {
		if !apkName.MatchString(entry.Name) || entry.Version == "" || byName[entry.Name].Name != "" {
			return nil, nil, errors.New("invalid package feed")
		}
		byName[entry.Name] = entry
		if strings.HasPrefix(entry.Name, "k2-") {
			targets = append(targets, entry.Name)
		}
	}
	slices.Sort(targets)
	allowed := make(map[string]string)
	var visit func(string)
	visit = func(name string) {
		entry, ok := byName[name]
		if !ok || allowed[name] != "" {
			return
		}
		allowed[name] = entry.Version
		for _, dep := range entry.Depends {
			if i := strings.IndexAny(dep, "<>=~"); i >= 0 {
				dep = dep[:i]
			}
			visit(dep)
		}
	}
	for _, name := range targets {
		visit(name)
	}
	return targets, allowed, nil
}

func (p *platform) solveK2(ctx context.Context, dir string) ([]packageChange, []string, error) {
	index, err := p.apk(ctx, dir, "query", "--from", "repositories", "--format", "json", "--fields", "name,version,depends", "*")
	if err != nil {
		return nil, nil, err
	}
	targets, allowed, err := packageTargets(index)
	if err != nil || len(targets) == 0 {
		return nil, nil, err
	}
	args := append([]string{"add", "--upgrade"}, targets...)
	output, err := p.apk(ctx, dir, append(args, "--simulate")...)
	if err != nil {
		return nil, nil, err
	}
	plan, err := parseChanges(output, allowed)
	return plan, args, err
}

func (p *platform) commitK2(ctx context.Context, dir string, reviewed []packageChange) error {
	plan, args, err := p.solveK2(ctx, dir)
	if err != nil || len(args) == 0 || len(plan) == 0 || !slices.Equal(plan, installItems(reviewed)) {
		return errors.New("K2 package plan changed")
	}
	// Run exactly the simulated targets. A client timeout must not interrupt APK.
	_, err = p.apk(context.Background(), dir, args...)
	return err
}

func (p *platform) packagePlan(ctx context.Context, url string) ([]packageChange, []byte, error) {
	key, err := os.ReadFile(filepath.Join(p.etc, "apk/keys/k2-unlocked.rsa.pub"))
	if err != nil {
		return nil, nil, err
	}
	dir := p.packageDir()
	keys := filepath.Join(dir, "keys")
	if err = os.MkdirAll(keys, 0700); err != nil {
		return nil, nil, err
	}
	if err = os.WriteFile(filepath.Join(keys, "k2-unlocked.rsa.pub"), key, 0600); err != nil {
		return nil, nil, err
	}
	tmp, err := os.MkdirTemp(dir, "index-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmp)
	path := filepath.Join(tmp, indexName)
	if err = download(ctx, url, path, 4<<20); err != nil {
		return nil, nil, err
	}
	if _, err = p.apk(ctx, tmp, "verify", path); err != nil {
		return nil, nil, err
	}
	plan, _, err := p.solveK2(ctx, tmp)
	if err != nil {
		return nil, nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return plan, b, os.Rename(path, filepath.Join(dir, indexName))
}

// Use the uncompressed sizes in the signed index before writing to the
// writable layer. Count the full new files, including files from SquashFS.
func (p *platform) packageSpace(ctx context.Context, dir string, changes []packageChange) bool {
	args := []string{"query", "--from", "repositories", "--fields", "name,version,installed-size", "--format", "json"}
	for _, c := range changes {
		args = append(args, c.Name)
	}
	b, err := p.apk(ctx, dir, args...)
	if err != nil {
		return false
	}
	var fs syscall.Statfs_t
	if syscall.Statfs("/", &fs) != nil {
		return false
	}
	return fitsPackages(b, changes, uint64(fs.Bavail)*uint64(fs.Bsize))
}

func fitsPackages(b []byte, changes []packageChange, free uint64) bool {
	var items []struct {
		Name, Version string
		Size          *uint64 `json:"installed-size"`
	}
	if json.Unmarshal(b, &items) != nil || len(items) != len(changes) {
		return false
	}
	remaining := map[string]string{}
	for _, c := range changes {
		remaining[c.Name] = c.Version
	}
	for _, item := range items {
		if item.Size == nil || item.Version == "" || remaining[item.Name] != item.Version || *item.Size > free {
			return false
		}
		free -= *item.Size
		delete(remaining, item.Name)
	}
	return len(remaining) == 0 && free >= 16<<20
}

func (p *platform) stagePackages(ctx context.Context, s packageState, dir string) error {
	url, err := p.feed()
	if err != nil {
		return err
	}
	index, err := os.ReadFile(filepath.Join(p.packageDir(), indexName))
	if err != nil {
		return err
	}
	planItems := installItems(s.Packages)
	data, _ := json.Marshal(planItems)
	if fmt.Sprintf("%x", sha256.Sum256(append(index, data...))) != s.ID {
		return errors.New("changed index")
	}
	if err = os.WriteFile(filepath.Join(dir, indexName), index, 0600); err != nil {
		return err
	}
	for _, item := range s.Packages {
		if !apkName.MatchString(item.Name) {
			return errors.New("invalid K2 package name")
		}
		file := item.Name + "-" + item.Version + ".apk"
		path := filepath.Join(dir, file)
		if err = download(ctx, strings.TrimSuffix(url, indexName)+file, path, 512<<20); err != nil {
			return err
		}
		if _, err = p.apk(ctx, dir, "verify", path); err != nil {
			return err
		}
	}
	plan, _, err := p.solveK2(ctx, dir)
	if err != nil || !slices.Equal(plan, planItems) {
		return errors.New("changed transaction")
	}
	return nil
}

// Moonraker is the print submission path. After closing it, ask Klipper
// directly to catch prints submitted during staging or shutdown.
func (p *platform) klipperIdle() bool { return p.klipperReadyForUpdate(false) }
func (p *platform) klipperReadyForUpdate(firmware bool) bool {
	status, err := p.klipperUpdateStatus(firmware)
	if err != nil {
		return !firmware
	}
	if !firmware {
		return updateBlockReason(status, false) == "" && (!klipperReady(status) || !status.Status.Config.Pending)
	}
	s := status.Status
	return updateIdle(status) && firmwareFilamentCheck(status) == nil && s.Extruder.off() && s.Bed.off() && s.Chamber.off()
}

func (p *platform) klipperUpdateStatus(firmware bool) (printerStatus, error) {
	return p.klipperUpdateStatusWithOwnership(firmware, false)
}

func (p *platform) klipperUpdateStatusWithOwnership(firmware, automatic bool) (printerStatus, error) {
	var status printerStatus
	c, err := net.DialTimeout("unix", filepath.Join(p.runtime, "klipper/klippy.sock"), 2*time.Second)
	if err != nil {
		return status, err
	}
	defer c.Close()
	if err = c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return status, err
	}
	objects := `"extruder":["target","power"],"heater_bed":["target","power"],"heater_generic chamber_heater":["target","power"],
		"webhooks":["state"],"print_stats":["state"],"idle_timeout":["state"],"motor_control":["motor_ready","is_homing"],
		"configfile":["save_config_pending"],"k2_cfs":["change_pending","filament_activity"]`
	if firmware {
		objects += `,"filament_switch_sensor filament_sensor":["filament_detected"],"box":["operation"],"box_api":["active_request_id"]`
	} else if automatic {
		objects += automaticOwnershipObjects
	}
	_, err = io.WriteString(c, `{"id":1,"method":"objects/query","params":{"objects":{`+objects+`}}}`+"\x03")
	if err != nil {
		return status, err
	}
	var response struct{ Result printerStatus }
	var buf bytes.Buffer
	b := make([]byte, 4096)
	for buf.Len() < 65536 {
		n, err := c.Read(b)
		if end := bytes.IndexByte(b[:n], 3); end >= 0 {
			buf.Write(b[:end])
			err = json.Unmarshal(buf.Bytes(), &response)
			return response.Result, err
		}
		if err != nil {
			return status, err
		}
		buf.Write(b[:n])
	}
	return status, errors.New("Klipper status response exceeds its limit")
}

func rc(service, action string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	_, err := command.Run(ctx, 16384, "rc-service", service, action)
	return err == nil
}

const packageUpdateBusy = "Printer busy. Check for updates again when idle."

func (p *platform) applyPackages(s packageState) string {
	const failed = "Package update failed. Check the printer and installed versions."
	root, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return "Update storage is unavailable."
	}
	defer root.Close()
	dir, err := os.MkdirTemp(p.mount, ".k2-apk-")
	if err != nil {
		return "Cannot prepare update storage."
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if p.stagePackages(ctx, s, dir) != nil {
		return "Could not verify the update. Check for updates again."
	}
	if !p.packageSpace(ctx, dir, s.Packages) {
		return "Could not confirm enough space for the update."
	}
	if s.AutomaticJob && !p.automaticPackageReady(ctx) {
		return packageUpdateBusy
	}
	status, err := p.prepareUpdate(ctx, false)
	if err != nil {
		var reason operationError
		if s.AutomaticJob && errors.As(err, &reason) && reason.code == "printer_busy" {
			return packageUpdateBusy
		}
		return err.Error()
	}
	services := []string{"k2-system", "k2-klipper", "k2-moonraker"}
	for _, name := range []string{"k2-touchscreen-backend", "k2-touchscreen", "k2-camera", "k2-print-watch", "k2-creality-bridge", "nginx"} {
		if _, err := os.Stat("/run/openrc/started/" + name); err == nil {
			services = append(services, name)
		}
	}
	if !rc("k2-moonraker", "stop") {
		return "Could not pause print submissions."
	}
	// A manual software repair may proceed with unavailable Klipper. An
	// unattended update must still positively establish no printer ownership.
	idle := false
	if s.AutomaticJob {
		status, err := p.klipperUpdateStatusWithOwnership(false, true)
		idle = err == nil && automaticPackageIdle(status) && !status.Status.Config.Pending
	} else {
		idle = p.klipperIdle()
	}
	if !idle {
		if !rc("k2-moonraker", "start") {
			return failed
		}
		return packageUpdateBusy
	}
	err = p.commitK2(ctx, dir, s.Packages)
	if !rc("k2-moonraker", "start") || err != nil {
		return failed
	}
	if !installedVersions(s.Packages) {
		return failed
	}
	wait, cancelWait := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelWait()
	for wait.Err() == nil {
		status, err = p.printer(wait)
		var current packageState
		if err == nil && klipperReady(status) &&
			control.Call(wait, filepath.Join(p.runtime, "system.sock"), "packages.status", &current) == nil &&
			current.Updating && current.Job == s.Job &&
			!slices.ContainsFunc(services, func(name string) bool { return !rc(name, "status") }) {
			for _, item := range s.Packages {
				switch item.Name {
				case "k2-network", "k2-boot-cleanup", "k2-application-settings", "k2-data-layout":
					return "Packages updated. Restart your printer to finish."
				}
			}
			return "Packages updated."
		}
		time.Sleep(2 * time.Second)
	}
	return "Packages installed. Check printer services before printing."
}
func installedVersions(changes []packageChange) bool {
	args := []string{"--repositories-file", "/dev/null", "--no-network", "list", "--installed", "--manifest"}
	for _, item := range changes {
		args = append(args, item.Name)
	}
	b, err := command.Run(context.Background(), 128<<10, "/sbin/apk", args...)
	if err != nil {
		return false
	}
	for _, c := range changes {
		if !strings.Contains("\n"+string(b), "\n"+c.Name+" "+c.Version+"\n") {
			return false
		}
	}
	return true
}
