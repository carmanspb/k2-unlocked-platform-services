package main

import (
	"errors"
	"slices"
	"strings"
)

type overrideSection struct {
	name, header string
	fields       map[string]string
	order        []string
	last         string
	indent       int
}

func (section *overrideSection) addLine(raw, line string) error {
	trimmed := strings.TrimLeft(line, " \t")
	indent := len(line) - len(trimmed)
	if section.last != "" && indent > section.indent {
		section.fields[section.last] += raw
		return nil
	}
	name := ""
	if option := configOption(trimmed, &name); option != "" {
		if _, exists := section.fields[option]; !exists {
			section.order = append(section.order, option)
		}
		section.fields[option] = raw
		section.last = option
		section.indent = indent
	} else {
		return errors.New("printer-overrides.cfg contains an unrecognized setting")
	}
	return nil
}

func overrideSectionName(line string) string {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
		return line[1 : len(line)-1]
	}
	return ""
}

func readOverrideSections(data []byte) ([]*overrideSection, error) {
	var sections []*overrideSection
	byName := map[string]*overrideSection{}
	var current *overrideSection
	for _, raw := range strings.SplitAfter(string(data), "\n") {
		line := configLine(raw)
		if line == "" {
			continue
		}
		raw = strings.TrimSuffix(raw, "\n") + "\n"
		if name := overrideSectionName(line); name != "" {
			current = byName[name]
			if current == nil {
				current = &overrideSection{name: name, header: raw, fields: map[string]string{}}
				byName[name] = current
				sections = append(sections, current)
			}
			current.last = ""
			continue
		}
		if current == nil {
			return nil, errors.New("printer-overrides.cfg contains settings outside a section")
		}
		if err := current.addLine(raw, line); err != nil {
			return nil, err
		}
	}
	return sections, nil
}

func overrideTemplateLine(raw string) string {
	if trimmed := strings.TrimLeft(raw, " \t"); strings.HasPrefix(trimmed, "#") {
		raw = strings.TrimPrefix(trimmed[1:], " ")
	}
	return configLine(raw)
}

type overrideTemplateSection struct {
	name  string
	lines []string
}

func splitOverrideTemplate(data []byte) []overrideTemplateSection {
	parts := []overrideTemplateSection{{}}
	for _, raw := range strings.SplitAfter(string(data), "\n") {
		if raw == "" {
			continue
		}
		raw = strings.TrimSuffix(raw, "\n") + "\n"
		if name := overrideSectionName(overrideTemplateLine(raw)); name != "" {
			parts = append(parts, overrideTemplateSection{name: name})
		}
		parts[len(parts)-1].lines = append(parts[len(parts)-1].lines, raw)
	}
	return parts
}

func mergeOverrideSection(template []string, live *overrideSection) []string {
	lines := []string{live.header}
	used := map[string]bool{}
	skipContinuation := false
	section := live.name
	for _, raw := range template[1:] {
		line := overrideTemplateLine(raw)
		if line != "" && line[0] != ' ' && line[0] != '\t' {
			option := configOption(line, &section)
			value, enabled := live.fields[option]
			skipContinuation = enabled
			if enabled {
				if !used[option] {
					lines = append(lines, value)
					used[option] = true
				}
				continue
			}
		} else if line != "" && skipContinuation {
			continue
		}
		lines = append(lines, raw)
	}
	for _, option := range live.order {
		if !used[option] {
			lines = append(lines, live.fields[option])
		}
	}
	return lines
}

// Klipper expands includes in place. Never reorder active sections across
// includes just to refresh template comments.
func activeHeaders(data []byte) []string {
	var headers []string
	for _, line := range strings.Split(string(data), "\n") {
		name := overrideSectionName(configLine(line))
		if name != "" && (len(headers) == 0 || headers[len(headers)-1] != name || strings.HasPrefix(name, "include ")) {
			headers = append(headers, name)
		}
	}
	return headers
}

func preserveOverrides(old, bundled []byte) ([]byte, error) {
	sections, err := readOverrideSections(old)
	if err != nil {
		return bundled, err
	}
	byName := map[string]*overrideSection{}
	for _, section := range sections {
		byName[section.name] = section
	}
	used := map[string]bool{}
	var lines []string
	for _, part := range splitOverrideTemplate(bundled) {
		if live := byName[part.name]; live != nil && !used[part.name] {
			lines = append(lines, mergeOverrideSection(part.lines, live)...)
			used[part.name] = true
		} else {
			lines = append(lines, part.lines...)
		}
	}
	// Keep printer-local sections and includes that are absent from the new template.
	for _, section := range sections {
		if !used[section.name] {
			lines = append(lines, "\n", section.header)
			for _, option := range section.order {
				lines = append(lines, section.fields[option])
			}
		}
	}
	content := []byte(strings.Join(lines, ""))
	if !slices.Equal(activeHeaders(old), activeHeaders(content)) {
		return old, nil
	}
	if len(content) > maxDefault {
		return nil, errors.New("printer-overrides.cfg with local settings exceeds the size limit")
	}
	return content, nil
}
