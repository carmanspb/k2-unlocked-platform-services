package main

import (
	"context"
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

type supplicant struct{ conn *net.UnixConn }

func (p *platform) connectSupplicant() (*supplicant, func(), error) {
	dir, err := os.MkdirTemp(p.runtime, "wpa-")
	if err != nil {
		return nil, nil, err
	}
	local := &net.UnixAddr{Name: filepath.Join(dir, "ctrl"), Net: "unixgram"}
	remote := &net.UnixAddr{Name: p.wpaSocket, Net: "unixgram"}
	conn, err := net.DialUnix("unixgram", local, remote)
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, err
	}
	return &supplicant{conn}, func() { conn.Close(); os.RemoveAll(dir) }, nil
}

func (w *supplicant) command(ctx context.Context, command string) (string, error) {
	deadline := time.Now().Add(2 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	if err := w.conn.SetDeadline(deadline); err != nil {
		return "", err
	}
	if _, err := w.conn.Write([]byte(command)); err != nil {
		return "", err
	}
	buffer := make([]byte, 16<<10)
	n, err := w.conn.Read(buffer)
	if err != nil {
		return "", err
	}
	if n == len(buffer) {
		return "", errors.New("supplicant response exceeds its size limit")
	}
	response := strings.TrimRight(string(buffer[:n]), "\n")
	if strings.HasPrefix(response, "FAIL") || response == "UNKNOWN COMMAND" {
		return "", errors.New("supplicant rejected the request")
	}
	return response, nil
}

func (w *supplicant) accept(ctx context.Context, command string) error {
	response, err := w.command(ctx, command)
	if err == nil && response != "OK" {
		err = errors.New("supplicant returned an unexpected response")
	}
	return err
}

func (p *platform) monitorSupplicant(ctx context.Context) (*supplicant, func()) {
	monitor, close, err := p.connectSupplicant()
	if err != nil {
		return nil, func() {}
	}
	if err := monitor.accept(ctx, "ATTACH"); err != nil {
		close()
		return nil, func() {}
	}
	return monitor, func() {
		_ = monitor.conn.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
		_, _ = monitor.conn.Write([]byte("DETACH"))
		close()
	}
}

var wrongKeyEvent = regexp.MustCompile(`^<[0-9]+>CTRL-EVENT-SSID-TEMP-DISABLED id=([0-9]+) .* reason=WRONG_KEY$`)

func (w *supplicant) reportsWrongKey(id string, deadline time.Time) bool {
	if err := w.conn.SetReadDeadline(deadline); err != nil {
		return false
	}
	var buffer [4096]byte
	for time.Now().Before(deadline) {
		n, err := w.conn.Read(buffer[:])
		if err != nil {
			return false
		}
		match := wrongKeyEvent.FindSubmatch(buffer[:n])
		if n < len(buffer) && match != nil && string(match[1]) == id {
			return true
		}
	}
	return false
}

func (w *supplicant) waitForAssociation(ctx context.Context, monitor *supplicant, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	for ctx.Err() == nil {
		status, err := w.command(ctx, "STATUS")
		if err != nil {
			if !time.Now().Before(deadline) {
				break
			}
			return err
		}
		fields := fieldMap(status)
		if fields["wpa_state"] == "COMPLETED" && fields["id"] == id {
			return nil
		}
		nextPoll := time.Now().Add(500 * time.Millisecond)
		if nextPoll.After(deadline) {
			nextPoll = deadline
		}
		if monitor != nil && monitor.reportsWrongKey(id, nextPoll) {
			return operationError{"wrong_password", "Check the Wi-Fi password and try again."}
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Until(nextPoll)):
		}
	}
	return operationError{"not_connected", "Could not connect to this network. Try again."}
}

func fieldMap(status string) map[string]string {
	result := make(map[string]string)
	for _, line := range strings.Split(status, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			result[key] = value
		}
	}
	return result
}

func (p *platform) wifiStatus(ctx context.Context) (any, error) {
	w, close, err := p.connectSupplicant()
	if err != nil {
		return nil, err
	}
	defer close()
	status, err := w.command(ctx, "STATUS")
	if err != nil {
		return nil, err
	}
	fields := fieldMap(status)
	network, err := networkStatus(p.wifi)
	if err != nil {
		return nil, err
	}
	var rssi *int
	if fields["wpa_state"] == "COMPLETED" {
		if poll, err := w.command(ctx, "SIGNAL_POLL"); err == nil {
			if value, err := strconv.Atoi(fieldMap(poll)["RSSI"]); err == nil {
				rssi = &value
			}
		}
	}
	return struct {
		State     string   `json:"state"`
		SSID      string   `json:"ssid"`
		Addresses []string `json:"addresses"`
		RSSI      *int     `json:"rssi,omitempty"`
	}{fields["wpa_state"], fields["ssid"], network.Addresses, rssi}, nil
}

type accessPoint struct {
	SSID      string `json:"ssid"`
	BSSID     string `json:"bssid"`
	Frequency int    `json:"frequency"`
	Signal    int    `json:"signal"`
	Flags     string `json:"flags"`
}

func parseScan(raw string) []accessPoint {
	networks := []accessPoint{}
	for i, line := range strings.Split(raw, "\n") {
		if i == 0 {
			continue
		}
		fields := strings.SplitN(line, "\t", 5)
		if len(fields) != 5 {
			continue
		}
		freq, freqErr := strconv.Atoi(fields[1])
		rssi, rssiErr := strconv.Atoi(fields[2])
		if freqErr != nil || rssiErr != nil {
			continue
		}
		networks = append(networks, accessPoint{fields[4], fields[0], freq, rssi, fields[3]})
		if len(networks) == 64 {
			break
		}
	}
	return networks
}

func (p *platform) wifiScan(ctx context.Context) (any, error) {
	w, close, err := p.connectSupplicant()
	if err != nil {
		return nil, err
	}
	defer close()
	if err := w.accept(ctx, "SCAN"); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(3 * time.Second):
	}
	results, err := w.command(ctx, "SCAN_RESULTS")
	if err != nil {
		return nil, err
	}
	return map[string]any{"networks": parseScan(results)}, nil
}

var networkID = regexp.MustCompile(`^[0-9]{1,6}$`)
var rawPSK = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)

func wifiCredentials(ssid, password string) (string, string, error) {
	if len(ssid) < 1 || len(ssid) > 32 || (password != "" && !rawPSK.MatchString(password) && (len(password) < 8 || len(password) > 63)) {
		return "", "", operationError{"invalid_params", "Check the network name and password, then try again."}
	}
	for _, char := range password {
		if char < 32 || char > 126 {
			return "", "", operationError{"invalid_params", "The password contains an unsupported character."}
		}
	}
	if password == "" {
		return hex.EncodeToString([]byte(ssid)), "key_mgmt NONE", nil
	}
	if rawPSK.MatchString(password) {
		return hex.EncodeToString([]byte(ssid)), "psk " + password, nil
	}
	// Supplicant accepts a quoted passphrase but its config escaping rules
	// differ from JSON. Derive the raw WPA PSK so no credential needs quoting.
	psk := wpaPSK(password, ssid)
	return hex.EncodeToString([]byte(ssid)), "psk " + psk, nil
}

func (p *platform) wifiConnect(ctx context.Context, input struct{ SSID, Password string }) (_ any, result error) {
	stage := "wifi.connect: validate credentials"
	defer func() {
		if result != nil {
			result = operationFailure{stage, result}
		}
	}()
	ssid, credential, err := wifiCredentials(input.SSID, input.Password)
	if err != nil {
		return nil, err
	}
	stage = "wifi.connect: verify persistent storage"
	persistent, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, err
	}
	defer persistent.Close()
	stage = "wifi.connect: open runtime directory"
	runtime, err := os.OpenRoot(p.runtime)
	if err != nil {
		return nil, err
	}
	defer runtime.Close()
	const runtimeProfile = "wpa_supplicant.conf"
	const persistentProfile = ".k2-unlocked/system/platform/network/wpa_supplicant.conf"
	stage = "wifi.connect: read runtime profile"
	priorRuntime, err := bootfile.Read(runtime, runtimeProfile, 64<<10, true)
	if err != nil {
		return nil, err
	}
	stage = "wifi.connect: read persistent profile"
	priorProfile, err := bootfile.Read(persistent, persistentProfile, 64<<10, true)
	hadProfile := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	stage = "wifi.connect: connect supplicant"
	w, close, err := p.connectSupplicant()
	if err != nil {
		return nil, err
	}
	defer close()
	stage = "wifi.connect: list existing networks"
	old, err := w.command(ctx, "LIST_NETWORKS")
	if err != nil {
		return nil, err
	}
	var enabled []string
	var current string
	for _, line := range strings.Split(old, "\n")[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) == 4 && networkID.MatchString(fields[0]) {
			if !strings.Contains(fields[3], "[DISABLED]") {
				enabled = append(enabled, fields[0])
			}
			if strings.Contains(fields[3], "[CURRENT]") {
				current = fields[0]
			}
		}
	}
	if len(enabled) > 16 {
		return nil, errors.New("too many active Wi-Fi profiles to switch safely")
	}
	stage = "wifi.connect: allocate network"
	id, err := w.command(ctx, "ADD_NETWORK")
	if err != nil || !networkID.MatchString(id) {
		return nil, errors.New("supplicant did not allocate a network")
	}
	saveAttempted, persistAttempted := false, false
	defer func() {
		if result == nil {
			return
		}
		restore, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var rollback error
		rollback = errors.Join(rollback, w.accept(restore, "REMOVE_NETWORK "+id))
		if current != "" {
			rollback = errors.Join(rollback, w.accept(restore, "SELECT_NETWORK "+current))
		}
		for _, oldID := range enabled {
			rollback = errors.Join(rollback, w.accept(restore, "ENABLE_NETWORK "+oldID))
		}
		if saveAttempted {
			rollback = errors.Join(rollback, bootfile.Publish(runtime, runtimeProfile, priorRuntime, 0600, true))
		}
		if persistAttempted {
			if hadProfile {
				rollback = errors.Join(rollback, bootfile.Publish(persistent, persistentProfile, priorProfile, 0600, true))
			} else if err := persistent.Remove(persistentProfile); !errors.Is(err, os.ErrNotExist) {
				rollback = errors.Join(rollback, err)
			}
		}
		if rollback != nil {
			result = operationError{"rollback_failed", "Wi-Fi settings could not be restored. Restart the printer before trying again."}
		}
	}()
	stage = "wifi.connect: configure and select network"
	// Use a separate socket so unsolicited events never consume command replies.
	// Poll association as usual if the event subscription is unavailable.
	var monitor *supplicant
	if input.Password != "" {
		var stopMonitoring func()
		monitor, stopMonitoring = p.monitorSupplicant(ctx)
		defer stopMonitoring()
	}
	for _, action := range []string{
		"SET_NETWORK " + id + " ssid " + ssid,
		"SET_NETWORK " + id + " " + credential,
		"SELECT_NETWORK " + id,
	} {
		if err := w.accept(ctx, action); err != nil {
			return nil, err
		}
	}
	stage = "wifi.connect: wait for association"
	if err := w.waitForAssociation(ctx, monitor, id); err != nil {
		return nil, err
	}
	stage = "wifi.connect: re-enable prior networks"
	for _, oldID := range enabled {
		if err := w.accept(ctx, "ENABLE_NETWORK "+oldID+" no-connect"); err != nil {
			return nil, err
		}
	}
	stage = "wifi.connect: save supplicant profile"
	saveAttempted = true
	if err := w.accept(ctx, "SAVE_CONFIG"); err != nil {
		return nil, err
	}
	stage = "wifi.connect: verify saved private profile"
	data, err := bootfile.Read(runtime, runtimeProfile, 64<<10, true)
	if err != nil {
		return nil, err
	}
	stage = "wifi.connect: persist private profile"
	persistAttempted = true
	if err := bootfile.Publish(persistent, persistentProfile, data, 0600, true); err != nil {
		return nil, err
	}
	return p.addressAfterJoin(ctx), nil
}

func wpaPSK(password, ssid string) string {
	key, err := pbkdf2.Key(sha1.New, password, []byte(ssid), 4096, 32)
	if err != nil {
		panic(fmt.Sprintf("invalid WPA key derivation parameters: %v", err))
	}
	return hex.EncodeToString(key)
}
