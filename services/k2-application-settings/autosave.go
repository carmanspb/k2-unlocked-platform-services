package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

// Klipper's ConfigAutoSave recognizes this complete header after normalizing CRLF.
const autoSaveMarker = "#*# <---------------------- SAVE_CONFIG ---------------------->"
const autoSaveHeader = autoSaveMarker + "\n" +
	"#*# DO NOT EDIT THIS BLOCK OR BELOW. The contents are auto-generated.\n#*#\n"

func splitAutoSave(data []byte) (regular, saved []byte, err error) {
	for offset := 0; offset < len(data); {
		end := bytes.IndexByte(data[offset:], '\n')
		if end < 0 {
			end = len(data)
		} else {
			end += offset + 1
		}
		if bytes.HasPrefix(data[offset:end], []byte("#*#")) {
			saved = data[offset:]
			if err := validateAutoSave(saved); err != nil {
				return nil, nil, err
			}
			return data[:offset], saved, nil
		}
		offset = end
	}
	return data, nil, nil
}

func validateAutoSave(saved []byte) error {
	normalized := strings.ReplaceAll(string(saved), "\r\n", "\n")
	if !strings.HasPrefix(normalized, autoSaveHeader) {
		return errors.New("printer.cfg has an incomplete SAVE_CONFIG header")
	}
	body := strings.TrimSuffix(normalized[len(autoSaveHeader):], "\n")
	if strings.Contains(body, autoSaveMarker) || !utf8.ValidString(body) || strings.ContainsAny(body, "\x00\r") {
		return errors.New("printer.cfg has invalid or multiple SAVE_CONFIG blocks")
	}
	section, option := "", ""
	fields := 0
	for _, raw := range strings.Split(body, "\n") {
		if raw == "#*#" {
			continue
		}
		line, ok := strings.CutPrefix(raw, "#*# ")
		if !ok {
			return errors.New("invalid data after SAVE_CONFIG header")
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section, option = strings.TrimSpace(line[1:len(line)-1]), ""
			if section == "" || strings.HasPrefix(strings.ToLower(section), "include ") {
				return errors.New("invalid SAVE_CONFIG section")
			}
			continue
		}
		if option != "" && (line[0] == ' ' || line[0] == '\t') {
			continue
		}
		option = configOption(line, &section)
		if section == "" || option == "" {
			return errors.New("invalid SAVE_CONFIG setting")
		}
		fields++
	}
	if fields == 0 {
		return errors.New("empty SAVE_CONFIG block")
	}
	return nil
}

func preserveAutoSave(old, bundled []byte) ([]byte, error) {
	_, saved, err := splitAutoSave(old)
	if err != nil || len(saved) == 0 {
		return bundled, err
	}
	regular, _, err := splitAutoSave(bundled)
	if err != nil {
		return nil, fmt.Errorf("bundled configuration: %w", err)
	}
	regular = commentSavedDefaults(regular, saved)
	// Keep the live block byte-for-byte, including its header and line endings.
	content := append(bytes.TrimRight(regular, " \t\r\n"), '\n', '\n')
	content = append(content, saved...)
	if len(content) > maxDefault {
		return nil, errors.New("printer.cfg with SAVE_CONFIG exceeds the size limit")
	}
	return content, nil
}

func configLine(line string) string {
	if comment := strings.IndexAny(line, "#;"); comment >= 0 {
		line = line[:comment]
	}
	return strings.TrimRight(line, " \t\r\n")
}

func configOption(line string, section *string) string {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return ""
	}
	if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
		*section = line[1 : len(line)-1]
		return ""
	}
	if separator := strings.IndexAny(line, ":="); separator >= 0 {
		return strings.ToLower(strings.TrimSpace(line[:separator]))
	}
	return ""
}

func savedConfigOptions(saved []byte) map[string]map[string]bool {
	options := map[string]map[string]bool{}
	section := ""
	for _, line := range strings.Split(string(saved), "\n") {
		option := configOption(configLine(strings.TrimPrefix(line, "#*# ")), &section)
		if option != "" {
			if options[section] == nil {
				options[section] = map[string]bool{}
			}
			options[section][option] = true
		}
	}
	return options
}

func commentSavedDefaults(regular, saved []byte) []byte {
	options := savedConfigOptions(saved)
	lines := strings.SplitAfter(string(regular), "\n")
	section := ""
	commentValue := false
	optionIndent := -1
	for i, line := range lines {
		cleaned := configLine(line)
		if cleaned == "" {
			continue
		}
		trimmed := strings.TrimLeft(cleaned, " \t")
		indent := len(cleaned) - len(trimmed)
		if optionIndent < 0 || indent <= optionIndent {
			option := configOption(trimmed, &section)
			optionIndent = indent
			if option == "" {
				optionIndent = -1
			}
			commentValue = options[section][option]
		}
		// As in Klipper SAVE_CONFIG, comment matching options and their continuation lines.
		// Otherwise the regular config would override the retained calibration on load.
		if commentValue {
			lines[i] = "#" + line
		}
	}
	return []byte(strings.Join(lines, ""))
}

func readActiveSetting(target *os.Root, entry plannedSetting) ([]byte, error) {
	old, err := bootfile.Read(target, entry.name, maxDefault, false)
	info, statErr := target.Lstat(entry.name)
	if err != nil || statErr != nil || !sameSetting(entry.existing, info) {
		return nil, fmt.Errorf("active settings changed before update: %s", entry.name)
	}
	return old, nil
}

func preparePrinterUpdate(target *os.Root, plan []plannedSetting) error {
	for i, entry := range plan {
		if (entry.name != "printer.cfg" && entry.name != "printer-overrides.cfg" && entry.name != "cartographer.cfg") || entry.existing == nil {
			continue
		}
		old, err := readActiveSetting(target, entry)
		if err != nil {
			return err
		}
		plan[i].content, err = preservePrinterSettings(entry.name, old, entry.content)
		if err != nil {
			return err
		}
	}
	return nil
}

func preservePrinterSettings(name string, old, bundled []byte) ([]byte, error) {
	switch name {
	case "printer.cfg":
		return preserveAutoSave(old, bundled)
	case "printer-overrides.cfg":
		return preserveOverrides(old, bundled)
	case "cartographer.cfg":
		return preserveCartographer(old, bundled)
	default:
		return bundled, nil
	}
}

// The RAM updater supplies the target model's template and streams the verified
// archived file. Empty output means the normal first-boot defaults suffice.
func mergeFirmwareSettings(input io.Reader, output io.Writer, name, path string) error {
	switch name {
	case "printer.cfg", "printer-overrides.cfg", "cartographer.cfg", "print-watch.cfg", "creality-bridge.cfg":
	default:
		return errors.New("unsupported firmware settings filename")
	}
	if path == "" {
		return errors.New("missing firmware settings template")
	}
	old, err := io.ReadAll(io.LimitReader(input, maxDefault+1))
	if err != nil || len(old) > maxDefault {
		return fmt.Errorf("cannot read archived %s within size limit", name)
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("invalid firmware %s template: %w", name, err)
	}
	defer root.Close()
	template, err := bootfile.Read(root, filepath.Base(path), maxDefault, false)
	if err != nil || len(template) == 0 || bytes.Contains(template, []byte("#*#")) ||
		!utf8.Valid(template) || bytes.IndexByte(template, 0) >= 0 {
		return fmt.Errorf("invalid firmware %s template", name)
	}
	var merged []byte
	if name == "print-watch.cfg" {
		merged = transferPrintWatchSettings(old, template)
	} else if name == "creality-bridge.cfg" {
		merged = transferBridgePreferences(old, template)
	} else {
		merged, err = preservePrinterSettings(name, old, template)
	}
	if err != nil || bytes.Equal(merged, template) {
		return err
	}
	if len(merged) > maxDefault {
		return fmt.Errorf("merged firmware %s exceeds the size limit", name)
	}
	n, err := output.Write(merged)
	if err == nil && n != len(merged) {
		err = io.ErrShortWrite
	}
	return err
}

// Retain the legacy RAM updater interface for older firmware bundles.
func mergeFirmwarePrinter(input io.Reader, output io.Writer, path string) error {
	return mergeFirmwareSettings(input, output, "printer.cfg", path)
}
