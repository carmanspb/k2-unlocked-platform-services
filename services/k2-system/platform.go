package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/command"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

type platform struct {
	endpoints                                                         updateEndpoints
	firmware                                                          firmwareJob
	firmwarePreferenceRoot                                            func() (*os.Root, error)
	firmwareAttemptReader                                             func(*os.Root) ([]byte, error)
	firmwareIdentityReader                                            func() (runningFirmware, error)
	lastBrightness                                                    int
	mount, device                                                     string
	runtime, etc                                                      string
	ethernet, wifi, wpaSocket                                         string
	internetURL, moonraker                                            string
	printWatchAgent, printWatchFeatureMethod, printWatchEnabledMethod string
	printWatchSocket                                                  string
	backlight, usbMount                                               string
	usbMountedID, usbMountedDev, usbEjectedID                         string
	approvedServices                                                  []string
	change                                                            sync.Mutex
	hardwareDraft                                                     *hardwareDraft
}

type connectionStatus struct {
	Link      bool     `json:"link"`
	Addresses []string `json:"addresses"`
}

func networkStatus(name string) (connectionStatus, error) {
	link, err := net.InterfaceByName(name)
	if err != nil {
		return connectionStatus{}, err
	}
	carrier, err := os.ReadFile(filepath.Join("/sys/class/net", name, "carrier"))
	if err != nil && link.Flags&net.FlagUp != 0 {
		return connectionStatus{}, err
	}
	status := connectionStatus{Link: strings.TrimSpace(string(carrier)) == "1", Addresses: []string{}}
	addresses, err := link.Addrs()
	for _, address := range addresses {
		if len(status.Addresses) == 32 {
			break
		}
		status.Addresses = append(status.Addresses, address.String())
	}
	return status, err
}

func checkedCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return command.Run(ctx, 64<<10, name, args...)
}

func (p *platform) register(methods map[string]method) {
	methods["firmware.check"] = noParams(p.checkFirmware)
	methods["firmware.channel.get"] = noParams(p.firmwareChannelGet)
	methods["firmware.channel.set"] = p.changeMethod(params(p.firmwareChannelSet))
	methods["firmware.install"] = p.changeMethod(params(p.installFirmware))
	methods["firmware.stage"] = p.changeMethod(params(p.stageFirmware))
	methods["firmware.status"] = noParams(p.firmwareStatus)
	methods["packages.status"] = noParams(p.packageStatus)
	methods["packages.check"] = noParams(p.checkPackages)
	methods["packages.start"] = p.changeMethod(params(p.startPackages))
	methods["packages.automatic"] = p.changeMethod(params(p.setPackageAutomatic))
	methods["usb.get"] = noParams(p.usbGet)
	methods["usb.mount"] = p.changeMethod(params(p.usbMountSelected))
	methods["usb.eject"] = p.changeMethod(params(p.usbEject))
	methods["usb.format"] = p.changeMethod(params(p.usbFormat))
	methods["usb.export"] = p.changeMethod(params(p.usbExport))
	methods["usb.logs"] = p.changeMethod(params(p.usbLogs))
	methods["hardware.get"] = params(p.hardwareGet)
	methods["hardware.set"] = p.changeMethod(p.outsidePackageUpdate(params(p.hardwareSet)))
	methods["hardware.patch"] = p.changeMethod(p.outsidePackageUpdate(params(p.hardwarePatch)))
	methods["hardware.discard"] = p.changeMethod(params(p.hardwareDiscard))
	methods["wifi.status"] = noParams(p.wifiStatus)
	methods["wifi.scan"] = p.changeMethod(noParams(p.wifiScan))
	methods["wifi.connect"] = wifiConnectMessages(p.changeMethod(params(p.wifiConnect)))
	methods["ethernet.status"] = noParams(func(_ context.Context) (any, error) { return networkStatus(p.ethernet) })
	methods["internet.check"] = noParams(p.internetCheck)
	methods["boot.get"] = noParams(p.bootGet)
	methods["boot.set"] = p.changeMethod(p.outsidePackageUpdate(bootSetMethod(bootFirmware)))
	methods["system.reboot"] = p.rebootMethod(func(ctx context.Context) error {
		_, err := checkedCommand(ctx, "/sbin/reboot")
		return err
	})
	methods["system.shutdown"] = p.powerMethod("shutdown", func(ctx context.Context, action string) error {
		// Only the two validated shutdown actions reach this privileged command.
		_, err := checkedCommand(ctx, "/sbin/"+action)
		return err
	})
	methods["web.get"] = noParams(p.webGet)
	methods["web.set"] = p.changeMethod(params(p.webSet))
	methods["service.get"] = params(p.serviceGet)
	methods["service.set"] = p.changeMethod(p.outsidePackageUpdate(params(p.serviceSet)))
	methods["timelapse.get"] = noParams(p.timelapseGet)
	methods["timelapse.set"] = p.changeMethod(p.outsidePackageUpdate(params(p.timelapseSet)))
	methods["print_watch.get"] = params(p.printWatchGet)
	methods["print_watch.set"] = p.changeMethod(params(p.printWatchSet))
	methods["timezone.get"] = noParams(p.timezoneGet)
	methods["timezone.set"] = p.changeMethod(params(p.timezoneSet))
	methods["sleep.get"] = noParams(p.sleepGet)
	methods["sleep.set"] = p.changeMethod(params(p.sleepSet))
	methods["backlight.set"] = p.changeMethod(params(p.backlightSet))
}

type operationError struct{ code, message string }

func (e operationError) Error() string { return e.message }

// operationFailure carries a fixed, developer-defined stage without exposing
// request data or raw backend error text in logs or the API response.
type operationFailure struct {
	stage string
	cause error
}

func (e operationFailure) Error() string { return e.stage }
func (e operationFailure) Unwrap() error { return e.cause }

func diagnosticCategory(err error) string {
	var opErr operationError
	switch {
	case errors.Is(err, bootfile.ErrPrivateFile):
		return "private file ownership or permissions rejected"
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	case errors.Is(err, os.ErrNotExist):
		return "required resource missing"
	case errors.Is(err, context.DeadlineExceeded):
		return "operation timed out"
	case errors.Is(err, context.Canceled):
		return "operation canceled"
	case errors.As(err, &opErr):
		return opErr.code
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return "network operation timed out"
	}
	return "backend operation failed"
}

func apiResult(value any, err error) (any, *control.APIError) {
	if err == nil {
		return value, nil
	}
	var failure operationFailure
	if errors.As(err, &failure) {
		log.Printf("Operation failed at %s: %s", failure.stage, diagnosticCategory(err))
	} else {
		log.Printf("Operation failed: %s", diagnosticCategory(err))
	}
	var opErr operationError
	if errors.As(err, &opErr) {
		return nil, apiError(opErr.code, opErr.message)
	}
	// Keep raw backend errors, credential-bearing paths and subprocess output
	// out of both the response and diagnostic log.
	return nil, apiError("operation_failed", "The system could not complete this operation. Try again.")
}

func noParams(run func(context.Context) (any, error)) method {
	return func(ctx context.Context, data json.RawMessage) (any, *control.APIError) {
		if len(data) != 0 && string(data) != "null" {
			var empty struct{}
			if err := control.Decode(data, &empty); err != nil {
				return nil, apiError("invalid_params", "This request does not accept additional settings.")
			}
		}
		return apiResult(run(ctx))
	}
}

func params[T any](run func(context.Context, T) (any, error)) method {
	return func(ctx context.Context, data json.RawMessage) (any, *control.APIError) {
		var input *T
		if err := control.Decode(data, &input); err != nil || input == nil {
			return nil, apiError("invalid_params", "Some required settings are missing or invalid. Check them and try again.")
		}
		return apiResult(run(ctx, *input))
	}
}

func (p *platform) changeMethod(run method) method {
	return func(ctx context.Context, data json.RawMessage) (any, *control.APIError) {
		if !p.change.TryLock() {
			return nil, apiError("busy", "Another system change is in progress. Try again in a few seconds.")
		}
		defer p.change.Unlock()
		return run(ctx, data)
	}
}

// Keep shared API errors stable while giving Wi-Fi callers actionable text.
func wifiConnectMessages(run method) method {
	return func(ctx context.Context, data json.RawMessage) (any, *control.APIError) {
		value, err := run(ctx, data)
		if err == nil {
			return value, nil
		}
		switch err.Code {
		case "busy":
			return nil, apiError(err.Code, "Another change is in progress. Try again in a few seconds.")
		case "invalid_params":
			if err.Message == "Some required settings are missing or invalid. Check them and try again." {
				return nil, apiError(err.Code, "Could not start the connection. Try again.")
			}
		case "operation_failed":
			return nil, apiError(err.Code, "Connection failed. Try again.")
		}
		return nil, err
	}
}

func (p *platform) internetCheck(ctx context.Context) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.internetURL, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	reachable := false
	response, err := client.Do(request)
	if err == nil {
		reachable = response.StatusCode == http.StatusNoContent
		response.Body.Close()
	}
	return map[string]bool{"reachable": reachable}, nil
}

var webRoots = map[string]string{"fluidd": "/var/www/fluidd", "mainsail": "/var/www/mainsail"}

func (p *platform) webGet(context.Context) (any, error) {
	target, err := os.Readlink(filepath.Join(p.runtime, "web/current"))
	if err != nil {
		return nil, err
	}
	for id, path := range webRoots {
		if target == path {
			if err := verifyWebRoot(path); err != nil {
				return nil, err
			}
			return map[string]string{"id": id}, nil
		}
	}
	return nil, errors.New("invalid runtime web selection")
}

func verifyWebRoot(path string) error {
	info, err := os.Stat(filepath.Join(path, "index.html"))
	if err != nil || !info.Mode().IsRegular() {
		return operationError{"not_installed", "The selected web interface is not installed."}
	}
	return nil
}

func replaceLink(root *os.Root, path, target string) error {
	tmp := filepath.Join(filepath.Dir(path), ".k2-link-"+rand.Text())
	if err := root.Symlink(target, tmp); err != nil {
		return err
	}
	defer root.Remove(tmp)
	return root.Rename(tmp, path)
}

func (p *platform) webSet(_ context.Context, input struct{ ID string }) (any, error) {
	path := webRoots[input.ID]
	if path == "" {
		return nil, operationError{"invalid_params", "Choose Fluidd or Mainsail."}
	}
	if err := verifyWebRoot(path); err != nil {
		return nil, err
	}
	storage, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, err
	}
	defer storage.Close()
	runtime, err := os.OpenRoot(p.runtime)
	if err != nil {
		return nil, err
	}
	defer runtime.Close()
	const saved = ".k2-unlocked/system/platform/web-current"
	const live = "web/current"
	old, err := storage.Readlink(saved)
	if err != nil || !slices.Contains([]string{webRoots["fluidd"], webRoots["mainsail"]}, old) {
		return nil, errors.New("existing persistent web selection is invalid")
	}
	if _, err := runtime.Readlink(live); err != nil {
		return nil, err
	}
	if err := replaceLink(storage, saved, path); err != nil {
		return nil, err
	}
	if err := replaceLink(runtime, live, path); err != nil {
		if rollback := replaceLink(storage, saved, old); rollback != nil {
			return nil, operationError{"rollback_failed", "The web interface change failed and the previous selection could not be restored. Restart the printer before trying again."}
		}
		return nil, err
	}
	return map[string]string{"id": input.ID}, nil
}

var safeService = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

func (p *platform) serviceGet(_ context.Context, input struct{ ID string }) (any, error) {
	if !slices.Contains(p.approvedServices, input.ID) || !safeService.MatchString(input.ID) {
		return nil, operationError{"not_allowed", "This service cannot be controlled on this firmware."}
	}
	states := make(map[string]bool)
	for label, path := range map[string]string{
		"running": filepath.Join("/run/openrc/started", input.ID),
		"enabled": filepath.Join("/etc/runlevels/default", input.ID),
	} {
		_, err := os.Stat(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		states[label] = err == nil
	}
	return states, nil
}

func (p *platform) serviceSet(ctx context.Context, input struct{ ID, Action, Transaction string }) (any, error) {
	if _, err := p.serviceGet(ctx, struct{ ID string }{input.ID}); err != nil {
		return nil, err
	}
	if input.Transaction != "" {
		if input.ID != "k2-klipper" || input.Action != "restart" {
			return nil, operationError{"invalid_params", "hardware transaction requires a Klipper restart"}
		}
		return p.restartStagedHardware(ctx, input.Transaction)
	}
	if p.activeHardwareDraft() != nil && (input.ID == klipperService || input.ID == hardwareBusService) {
		return nil, operationError{"busy", "finish or discard the pending hardware change first"}
	}
	if input.ID == klipperService || input.ID == hardwareBusService {
		installed, err := p.hardwareBusInstalled()
		if err != nil {
			return nil, err
		}
		if installed && (input.Action == "start" || input.Action == "stop" || input.Action == "restart") {
			if err := p.pairedService(ctx, input.ID, input.Action); err != nil {
				return nil, err
			}
			return p.serviceGet(ctx, struct{ ID string }{input.ID})
		}
	}
	var err error
	switch input.Action {
	case "start", "stop", "restart":
		_, err = checkedCommand(ctx, "rc-service", input.ID, input.Action)
	case "enable":
		_, err = checkedCommand(ctx, "rc-update", "add", input.ID, "default")
	case "disable":
		_, err = checkedCommand(ctx, "rc-update", "del", input.ID, "default")
	default:
		return nil, operationError{"invalid_params", "Choose a supported service action."}
	}
	if err != nil {
		return nil, err
	}
	return p.serviceGet(ctx, struct{ ID string }{input.ID})
}

func (p *platform) timezoneGet(context.Context) (any, error) {
	etc, err := os.OpenRoot(p.etc)
	if err != nil {
		return nil, err
	}
	defer etc.Close()
	data, err := bootfile.Read(etc, "timezone", 256, false)
	if err != nil {
		return nil, err
	}
	return map[string]string{"zone": strings.TrimSpace(string(data))}, nil
}

func (p *platform) timezoneSet(_ context.Context, input struct{ Zone string }) (any, error) {
	if input.Zone == "." || !fs.ValidPath(input.Zone) || len(input.Zone) > 128 ||
		strings.ContainsAny(input.Zone, "\\\x00") || strings.ContainsFunc(input.Zone, unicode.IsSpace) {
		return nil, operationError{"invalid_params", "Choose an available time zone."}
	}
	const zones = "/usr/share/zoneinfo"
	db, err := os.OpenRoot(zones)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	f, err := db.Open(input.Zone)
	if err != nil {
		return nil, operationError{"invalid_params", "This time zone is unavailable."}
	}
	defer f.Close()
	magic := [4]byte{}
	if _, err := io.ReadFull(f, magic[:]); err != nil || string(magic[:]) != "TZif" {
		return nil, operationError{"invalid_params", "This time zone is unavailable."}
	}
	etc, err := os.OpenRoot(p.etc)
	if err != nil {
		return nil, err
	}
	defer etc.Close()
	zoneData, err := bootfile.Read(etc, "timezone", 256, false)
	existed := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := bootfile.Publish(etc, "timezone", []byte(input.Zone+"\n"), 0644, true); err != nil {
		return nil, err
	}
	if err := replaceLink(etc, "localtime", filepath.Join(zones, input.Zone)); err != nil {
		var rollback error
		if existed {
			rollback = bootfile.Publish(etc, "timezone", zoneData, 0644, true)
		} else {
			rollback = etc.Remove("timezone")
		}
		return nil, errors.Join(err, rollback)
	}
	return map[string]string{"zone": input.Zone}, nil
}

const sleepFile = ".k2-unlocked/system/platform/display-sleep"

func (p *platform) sleepGet(context.Context) (any, error) {
	storage, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, err
	}
	defer storage.Close()
	data, err := bootfile.Read(storage, sleepFile, 16, false)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]int{"seconds": 600}, nil
	}
	if err != nil {
		return nil, err
	}
	value, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || value < 0 || value > 86400 {
		return nil, errors.New("invalid stored display sleep timeout")
	}
	return map[string]int{"seconds": value}, nil
}

func (p *platform) sleepSet(_ context.Context, input struct{ Seconds *int }) (any, error) {
	if input.Seconds == nil || *input.Seconds < 0 || *input.Seconds > 86400 {
		return nil, operationError{"invalid_params", "Choose a sleep delay between 0 and 86400 seconds."}
	}
	storage, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, err
	}
	defer storage.Close()
	if err := bootfile.Publish(storage, sleepFile, []byte(strconv.Itoa(*input.Seconds)+"\n"), 0644, true); err != nil {
		return nil, err
	}
	return map[string]int{"seconds": *input.Seconds}, nil
}

// Sysfs reports a page-sized stat size even when the value is only a few bytes.
// Bound the content read without applying bootfile.Read's stat-size check.
func readBacklightValue(device *os.Root, name string) (int, error) {
	file, err := device.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("backlight value is not a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 33))
	if err != nil {
		return 0, err
	}
	if len(raw) > 32 {
		return 0, errors.New("backlight value is too long")
	}
	return strconv.Atoi(strings.TrimSpace(string(raw)))
}

func (p *platform) backlightSet(_ context.Context, input struct {
	Percent *int
	On      *bool
}) (any, error) {
	if (input.Percent == nil) == (input.On == nil) || (input.Percent != nil && (*input.Percent < 0 || *input.Percent > 100)) {
		return nil, operationError{"invalid_params", "Choose on, off, or a brightness from 0 to 100 percent."}
	}
	path := p.backlight
	if path == "" {
		paths, err := filepath.Glob("/sys/class/backlight/*/brightness")
		if err != nil || len(paths) != 1 {
			return nil, errors.New("select a backlight by its sysfs path")
		}
		path = filepath.Dir(paths[0])
	}
	device, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	defer device.Close()
	maximum, err := readBacklightValue(device, "max_brightness")
	if err != nil || maximum < 1 || maximum > 1<<20 {
		return nil, errors.New("invalid maximum brightness")
	}

	var brightness int
	switch {
	case input.Percent != nil:
		brightness = (maximum*(*input.Percent) + 50) / 100
	case *input.On:
		brightness = p.lastBrightness
		if brightness == 0 {
			brightness = maximum
		}
	default:
		current, err := readBacklightValue(device, "brightness")
		if err != nil || current < 0 || current > maximum {
			return nil, errors.New("invalid current backlight brightness")
		}
		if current > 0 {
			p.lastBrightness = current
		}
	}
	err = device.WriteFile("brightness", []byte(strconv.Itoa(brightness)+"\n"), 0)
	if err == nil && brightness > 0 {
		p.lastBrightness = brightness
	}
	return map[string]bool{"applied": err == nil}, err
}
