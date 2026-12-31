package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

var scopes = []string{"printer", "moonraker", "camera", "touchscreen", "creality-bridge", "print-watch", "timelapse"}

func scopePrefix(scope string) string {
	if scope == "printer" {
		return "klipper/"
	}
	return scope + "/"
}

func targetInScope(scope, target string) bool {
	switch scope {
	case "printer":
		return validPath(target) && !strings.Contains(target, "/") && strings.HasSuffix(target, ".cfg") && target != "moonraker.conf"
	case "moonraker":
		return target == "moonraker.conf"
	case "touchscreen":
		return target == "k2-unlocked-services/touchscreen.cfg"
	case "camera":
		return target == "k2-unlocked-services/camera.cfg"
	case "creality-bridge":
		return target == "k2-unlocked-services/creality-bridge.cfg" || target == "k2-unlocked-services/creality-bridge.json"
	case "timelapse":
		return target == "k2-unlocked-services/timelapse.cfg"
	case "print-watch":
		return target == "k2-unlocked-services/print-watch.cfg"
	default:
		return false
	}
}

func readEntries(defaults *os.Root, name string) ([]setting, error) {
	data, err := readRegular(defaults, name, 64<<10)
	if err != nil {
		return nil, err
	}
	var entries []setting
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entries); err != nil {
		return nil, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("unexpected content after settings manifest")
	}
	return entries, nil
}

func loadScopes(defaults *os.Root, selected string) (map[string][]setting, error) {
	result := map[string][]setting{}
	known := false
	for _, scope := range scopes {
		if selected != "" && selected != scope {
			continue
		}
		known = true
		entries, err := readEntries(defaults, "manifests/"+scope+".json")
		if errors.Is(err, fs.ErrNotExist) && selected == "" {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read %s settings manifest: %w", scope, err)
		}
		prefix := scopePrefix(scope)
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Source, prefix) || !targetInScope(scope, entry.Target) {
				return nil, fmt.Errorf("settings mapping is outside %s scope", scope)
			}
		}
		result[scope] = entries
	}
	if !known {
		return nil, fmt.Errorf("unknown settings scope %q", selected)
	}
	return result, nil
}

// A package-owned manifest supersedes only the legacy mappings for that scope.
func remainingLegacy(entries []setting, manifests map[string][]setting) []setting {
	var result []setting
	for _, entry := range entries {
		replaced := false
		for scope := range manifests {
			if strings.HasPrefix(entry.Source, scopePrefix(scope)) || targetInScope(scope, entry.Target) {
				replaced = true
				break
			}
		}
		if !replaced {
			result = append(result, entry)
		}
	}
	return result
}

func openScopedState(storage *os.Root) (*os.Root, error) {
	parent, err := bootfile.OpenDir(storage, ".k2-unlocked/system/platform/private")
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	return privateStateDirectory(parent, "application-settings")
}

func readScopeState(state *os.Root, name string) (map[string]string, error) {
	info, err := state.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || stat.Nlink != 1 ||
		int(stat.Uid) != os.Geteuid() {
		return nil, errors.New("unsafe scoped settings state file")
	}
	data, err := bootfile.Read(state, name, 64<<10, false)
	if err != nil {
		return nil, err
	}
	var result map[string]string
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	for target, digest := range result {
		decoded, err := hex.DecodeString(digest)
		if !validPath(target) || err != nil || len(decoded) != sha256.Size {
			return nil, errors.New("invalid scoped settings state")
		}
	}
	normalized := make(map[string]string, len(result))
	changed := false
	for target, digest := range result {
		flat := target
		if name == "printer.json" && strings.HasPrefix(target, "klipper/") {
			flat = strings.TrimPrefix(target, "klipper/")
		} else if name == "moonraker.json" && target == "moonraker/moonraker.conf" {
			flat = "moonraker.conf"
		} else if name == "creality-bridge.json" && target == "creality-bridge/creality-bridge.json" {
			flat = "k2-unlocked-services/creality-bridge.json"
		}
		if !validPath(flat) {
			return nil, errors.New("invalid migrated scoped settings state")
		}
		if existing, ok := normalized[flat]; ok && existing != digest {
			return nil, fmt.Errorf("conflicting scoped settings state for %s", flat)
		}
		normalized[flat] = digest
		changed = changed || flat != target
	}
	if changed {
		encoded, err := json.Marshal(normalized)
		if err != nil {
			return nil, err
		}
		if err := bootfile.Publish(state, name, append(encoded, '\n'), 0600, true); err != nil {
			return nil, fmt.Errorf("migrate scoped settings state: %w", err)
		}
	}
	return normalized, nil
}

func settingsDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type settingChange struct {
	entry plannedSetting
	old   []byte
}

// Recognize the one default-only Print Watch migration, including an
// upgrade before the first scope state was recorded. Subsequent unrelated
// updates must continue to follow the normal provisioning policy.
func printThresholdUpgrade(entry plannedSetting, previous string) bool {
	if entry.name != "k2-unlocked-services/print-watch.cfg" || entry.existing == nil {
		return false
	}
	before := bytes.Replace(entry.content, []byte(newPrintThreshold), []byte(oldPrintThreshold), 1)
	// An untracked pre-evidence installation can use the older threshold-only
	// migration. Once the bundled evidence setting appears, a managed update
	// must install the new defaults instead of preserving unrelated old values.
	untrackedLegacy := previous == "" && !bytes.Contains(entry.content, []byte("\nbed_debris_alert_capture_dir="))
	return !bytes.Equal(before, entry.content) && (untrackedLegacy || previous == settingsDigest(before))
}

const oldPrintThreshold = "\nfailed_print_threshold=0.75\n"
const newPrintThreshold = "\nfailed_print_threshold=0.67\n"

func changesForScope(target *os.Root, plan []plannedSetting, previous map[string]string, explicit bool) ([]settingChange, map[string]string, error) {
	var changes []settingChange
	next := map[string]string{}
	// A Config APK trigger is an explicit update of the printer scope, even
	// if individual defaults did not change. Recover an interrupted package
	// update on boot when the recorded bundled digests differ. Ordinary boots
	// and unrelated scope upgrades must not rewrite printer settings.
	printerScope, printerChanged := false, false
	for _, entry := range plan {
		printerScope = printerScope || entry.name == "printer.cfg"
		printerChanged = printerChanged || (previous[entry.name] != "" && previous[entry.name] != settingsDigest(entry.content))
	}
	rebuildPrinter := printerScope && (explicit || printerChanged)
	for _, entry := range plan {
		digest := settingsDigest(entry.content)
		next[entry.name] = digest
		// Timelapse is an independent user-local settings file.
		preserved := entry.name == "k2-unlocked-services/timelapse.cfg"
		changed := previous != nil && previous[entry.name] != "" && previous[entry.name] != digest
		migratePrint := printThresholdUpgrade(entry, previous[entry.name])
		if entry.existing != nil && !migratePrint && (preserved || (!rebuildPrinter && !changed && !(explicit && previous[entry.name] == ""))) {
			continue
		}
		change := settingChange{entry: entry}
		if entry.existing != nil {
			old, err := readActiveSetting(target, entry)
			if err != nil {
				return nil, nil, err
			}
			change.old = old
			change.entry.content, err = preservePrinterSettings(entry.name, old, entry.content)
			if err != nil {
				return nil, nil, err
			}
			if migratePrint {
				// Only the exact bundled CFG line is a migration target.
				// Preserve explicit overrides, legacy JSON and unrelated keys.
				change.entry.content = bytes.Replace(old, []byte(oldPrintThreshold), []byte(newPrintThreshold), 1)
			} else if entry.name == "k2-unlocked-services/print-watch.cfg" {
				change.entry.content = transferPrintWatchSettings(old, entry.content)
			} else if entry.name == "k2-unlocked-services/creality-bridge.cfg" {
				change.entry.content = transferBridgePreferences(old, entry.content)
			}
			if bytes.Equal(old, change.entry.content) {
				continue
			}
		}
		changes = append(changes, change)
	}
	return changes, next, nil
}

func rollbackSettings(target *os.Root, changes []settingChange) error {
	var result error
	for i := len(changes) - 1; i >= 0; i-- {
		change := changes[i]
		data, err := bootfile.Read(target, change.entry.name, maxDefault, false)
		if errors.Is(err, fs.ErrNotExist) && change.entry.existing == nil {
			continue
		}
		if err != nil || !bytes.Equal(data, change.entry.content) {
			// A failed attempt may have left the old file intact. Never overwrite an unrelated edit.
			if err == nil && change.entry.existing != nil && bytes.Equal(data, change.old) {
				continue
			}
			result = errors.Join(result, fmt.Errorf("cannot safely roll back %s", change.entry.name))
			continue
		}
		if change.entry.existing == nil {
			result = errors.Join(result, target.Remove(change.entry.name))
			continue
		}
		current, err := target.Lstat(change.entry.name)
		if err == nil {
			err = installSetting(target, change.entry.name, change.old, nil, current, true)
		}
		result = errors.Join(result, err)
	}
	return result
}

func applyScope(target, state *os.Root, stateName string, changes []settingChange, next map[string]string) error {
	oldState, err := bootfile.Read(state, stateName, 64<<10, false)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for i, change := range changes {
		entry := change.entry
		if err := installSetting(target, entry.name, entry.content, nil, entry.existing, true); err != nil {
			return errors.Join(err, rollbackSettings(target, changes[:i+1]))
		}
	}
	data, err := json.Marshal(next)
	if err == nil {
		err = bootfile.Publish(state, stateName, append(data, '\n'), 0600, true)
	}
	if err != nil {
		// Publication can fail after the atomic rename (for example during directory sync).
		// Restore the previous state if the new bytes became visible before rolling back files.
		current, readErr := bootfile.Read(state, stateName, 64<<10, false)
		var restoreErr error
		if readErr == nil && bytes.Equal(current, append(data, '\n')) {
			if oldState == nil {
				restoreErr = state.Remove(stateName)
			} else {
				restoreErr = bootfile.Publish(state, stateName, oldState, 0600, true)
			}
		}
		return errors.Join(err, restoreErr, rollbackSettings(target, changes))
	}
	return nil
}

func updateScope(defaults, target, storage, state *os.Root, model, scope string, entries []setting, explicit bool) error {
	lock, err := state.OpenFile(".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	name := scope + ".json"
	previous, err := readScopeState(state, name)
	if err != nil {
		return err
	}
	plan, err := planSettings(defaults, target, model, entries)
	if err != nil {
		return err
	}
	changes, next, err := changesForScope(target, plan, previous, explicit)
	if err != nil {
		return err
	}
	for _, change := range changes {
		if change.entry.existing != nil {
			backups, err := bootfile.OpenDir(storage, backupDir)
			if err != nil {
				return err
			}
			defer backups.Close()
			tree := target
			prefix := "config"
			if scope != "printer" && scope != "moonraker" {
				child := "k2-unlocked-services"
				tree, err = bootfile.OpenDir(target, child)
				if err != nil {
					return err
				}
				defer tree.Close()
				prefix = "config/" + child
			}
			include := scopeBackupFilter(scope, changes)
			if err := backupConfigTreeSelected(tree, backups, scope, prefix, time.Now(), include); err != nil {
				return fmt.Errorf("back up settings before %s update: %w", scope, err)
			}
			break
		}
	}
	if len(changes) == 0 && maps.Equal(previous, next) {
		return nil
	}
	return applyScope(target, state, name, changes, next)
}

func scopeBackupFilter(scope string, changes []settingChange) func(string) bool {
	switch scope {
	case "printer":
		return func(name string) bool { return strings.HasSuffix(name, ".cfg") }
	case "moonraker":
		return func(name string) bool { return name == "moonraker.conf" }
	}
	names := make(map[string]bool)
	for _, change := range changes {
		if change.entry.existing != nil {
			names[strings.TrimPrefix(change.entry.name, "k2-unlocked-services/")] = true
		}
	}
	return func(name string) bool { return names[name] }
}

func provisionScoped(defaults, target, storage *os.Root, model, selected string, manifests map[string][]setting) error {
	state, err := openScopedState(storage)
	if err != nil {
		return err
	}
	defer state.Close()
	for _, scope := range scopes {
		if entries, ok := manifests[scope]; ok {
			if err := updateScope(defaults, target, storage, state, model, scope, entries, selected != ""); err != nil {
				return fmt.Errorf("apply %s settings: %w", scope, err)
			}
		}
	}
	return nil
}
