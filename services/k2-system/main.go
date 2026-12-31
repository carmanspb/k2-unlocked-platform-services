package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const maxConnections = 8

type method func(context.Context, json.RawMessage) (any, *control.APIError)

func handle(conn net.Conn, methods map[string]method) {
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return
	}
	var response control.Response
	line, err := control.ReadLine(conn, control.RequestLimit)
	var request control.Request
	switch {
	case err != nil || control.Decode(line, &request) != nil || request.Method == "":
		response.Error = apiError("invalid_request", "The system could not read this request. Try again.")
	case request.Version != 1:
		response.Error = apiError("unsupported_version", "The application and system service use incompatible API versions. Upgrade the firmware.")
	case methods[request.Method] == nil:
		response.Error = apiError("method_not_found", "This feature is not available in the installed system service. Upgrade the firmware.")
	default:
		timeout := 45 * time.Second
		if request.Method == "usb.logs" {
			timeout = 10 * time.Minute
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		response.Result, response.Error = methods[request.Method](ctx, request.Params)
		cancel()
		if response.Error != nil {
			// Only a registered method and a server-defined error code are logged.
			log.Printf("API method %s failed: %s", request.Method, response.Error.Code)
		}
	}
	encoded, err := json.Marshal(response)
	if err != nil || len(encoded) >= control.ResponseLimit {
		encoded = []byte(`{"error":{"code":"response_limit","message":"The system response was too large. Try again."}}`)
	}
	if err := conn.SetWriteDeadline(time.Now().Add(time.Second)); err == nil {
		_, _ = conn.Write(append(encoded, '\n'))
	}
}

func apiError(code, message string) *control.APIError {
	return &control.APIError{Code: code, Message: message}
}

func serve(ctx context.Context, listener net.Listener, methods map[string]method) error {
	defer listener.Close()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, maxConnections)
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case slots <- struct{}{}:
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer func() { <-slots }()
				handle(conn, methods)
			}()
		default:
			_ = conn.Close()
		}
	}
}

func listen(path string, group int) (*net.UnixListener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	// The directory is built by OpenRC or created above. Restrict the socket
	// from the moment bind creates it, then apply the configured group.
	oldMask := syscall.Umask(0177)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(oldMask)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(os.Chown(path, -1, group), os.Chmod(path, fs.FileMode(0660))); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func identityMethods(cache *identityCache, fallback string) map[string]method {
	methods := make(map[string]method)
	for _, field := range []string{"model", "serial", "hostname"} {
		methods["factory."+field] = func(_ context.Context, params json.RawMessage) (any, *control.APIError) {
			if len(params) != 0 && string(params) != "{}" && string(params) != "null" {
				return nil, apiError("invalid_params", "This request does not accept additional settings.")
			}
			value, err := cache.get()
			if err != nil {
				if field == "hostname" {
					if hostname, err := fallbackHostname(fallback); err == nil {
						return map[string]string{"hostname": hostname}, nil
					}
				}
				return nil, apiError("identity_unavailable", "The printer identity could not be read. Restart the printer and try again.")
			}
			fields := map[string]string{"model": value.model, "serial": value.serial, "hostname": value.hostname}
			return map[string]string{field: fields[field]}, nil
		}
	}
	return methods
}

func serviceScope(inner method, allowed []string) method {
	return func(ctx context.Context, params json.RawMessage) (any, *control.APIError) {
		var request struct{ ID string }
		if err := json.Unmarshal(params, &request); err != nil {
			return nil, apiError("invalid_params", "Choose a service.")
		}
		for _, name := range allowed {
			if request.ID == name {
				return inner(ctx, params)
			}
		}
		return nil, apiError("not_allowed", "This service cannot be controlled here.")
	}
}

func (p *platform) moonrakerServiceMethods(methods map[string]method, allowed []string) map[string]method {
	setService := serviceScope(methods["service.set"], allowed)
	scopedMethods := map[string]method{
		"system.reboot":   methods["system.reboot"],
		"system.shutdown": methods["system.shutdown"],
		"timelapse.get":   methods["timelapse.get"],
		"timelapse.set":   methods["timelapse.set"],
		"service.get":     serviceScope(methods["service.get"], allowed),
		"service.set": func(ctx context.Context, params json.RawMessage) (any, *control.APIError) {
			var request struct{ Action string }
			if err := json.Unmarshal(params, &request); err != nil ||
				(request.Action != "start" && request.Action != "stop" && request.Action != "restart") {
				return nil, apiError("invalid_params", "Choose start, stop, or restart.")
			}
			return setService(ctx, params)
		},
	}
	if slices.Contains(allowed, "k2-print-watch") {
		scopedMethods["print_watch.get"] = p.localPrintWatchMethod("print_watch.get")
		scopedMethods["print_watch.set"] = p.changeMethod(p.outsidePackageUpdate(p.localPrintWatchMethod("print_watch.set")))
	}
	return scopedMethods
}

func run() error {
	socket := flag.String("socket", control.Socket, "local API socket")
	group := flag.Int("socket-gid", 0, "group authorized to access the system API")
	serviceSocket := flag.String("service-socket", "/run/k2-unlocked/moonraker-services.sock", "Moonraker service API socket")
	serviceGroup := flag.Int("service-socket-gid", 0, "group authorized to manage approved services")
	factory := flag.String("factory-device", "/dev/mmcblk0", "factory eMMC block device")
	fallback := flag.String("hostname-file", "/etc/hostname", "hostname fallback file")
	var platform platform
	// Both API listeners join their request workers before run returns.
	// Finish any accepted bell pulse so shutdown explicitly switches it off.
	defer platform.sound.workers.Wait()
	platform.endpoints.flags(flag.CommandLine)
	worker := flag.Bool("package-worker", false, "apply an accepted K2 package transaction")
	flag.StringVar(&platform.usbMount, "usb-mount", "/mnt/exUDISK", "managed USB mount point")
	flag.StringVar(&platform.mount, "mount", udisk.Mount, "UDISK mount")
	flag.StringVar(&platform.device, "udisk-device", udisk.Device, "expected UDISK device")
	flag.StringVar(&platform.runtime, "runtime", "/run/k2-unlocked", "service runtime directory")
	flag.StringVar(&platform.etc, "etc", "/etc", "managed system setting directory")
	flag.StringVar(&platform.ethernet, "ethernet", "eth0", "Ethernet interface")
	flag.StringVar(&platform.wifi, "wifi", "wlan0", "Wi-Fi interface")
	flag.StringVar(&platform.wpaSocket, "wpa-socket", "/run/wpa_supplicant/wlan0", "wpa_supplicant control socket")
	flag.StringVar(&platform.internetURL, "internet-url", "https://connectivitycheck.gstatic.com/generate_204", "Internet probe URL")
	flag.StringVar(&platform.moonraker, "moonraker", "http://127.0.0.1:7125", "local Moonraker base URL")
	flag.StringVar(&platform.printWatchAgent, "print-watch-agent", "k2-print-watch", "Print Watch Moonraker agent name")
	flag.StringVar(&platform.printWatchSocket, "print-watch-socket", "/run/k2-unlocked/print-watch/control.sock", "local Print Watch control socket")
	flag.StringVar(&platform.printWatchFeatureMethod, "print-watch-feature-method", "print_watch_feature_get", "Print Watch feature get method")
	flag.StringVar(&platform.printWatchEnabledMethod, "print-watch-enabled-method", "print_watch_set_enabled", "Print Watch enable method")
	flag.StringVar(&platform.backlight, "backlight", "", "backlight sysfs directory, defaults to the only installed panel")
	approved := flag.String("services", "", "comma-separated services on the system API")
	moonrakerApproved := flag.String("moonraker-services", "", "comma-separated services on the Moonraker API")
	flag.Parse()
	if err := platform.endpoints.validate(); err != nil {
		return err
	}
	if *worker {
		return platform.packageWorker()
	}
	generalServices := strings.Split(*approved, ",")
	moonrakerServices := strings.Split(*moonrakerApproved, ",")
	platform.approvedServices = append(generalServices, moonrakerServices...)
	listener, err := listen(*socket, *group)
	if err != nil {
		return err
	}
	serviceListener, err := listen(*serviceSocket, *serviceGroup)
	if err != nil {
		listener.Close()
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	cache := &identityCache{read: func() (identity, error) { return readFactory(*factory) }}
	methods := identityMethods(cache, *fallback)
	platform.register(methods)
	go platform.confirmFirmware(ctx)
	go platform.packageSchedule(ctx)
	serviceMethods := platform.moonrakerServiceMethods(methods, moonrakerServices)
	methods["service.get"] = serviceScope(methods["service.get"], generalServices)
	methods["service.set"] = serviceScope(methods["service.set"], generalServices)
	serviceErrors := make(chan error, 1)
	mainErrors := make(chan error, 1)
	go func() { serviceErrors <- serve(ctx, serviceListener, serviceMethods) }()
	go func() { mainErrors <- serve(ctx, listener, methods) }()
	go platform.watchUSB(ctx)
	log.Print("K2 System API ready")
	serviceFirst := false
	select {
	case err = <-mainErrors:
	case err = <-serviceErrors:
		serviceFirst = true
	}
	cancel()
	if serviceFirst {
		return errors.Join(err, <-mainErrors)
	}
	return errors.Join(err, <-serviceErrors)
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
