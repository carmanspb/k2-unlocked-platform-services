package main

import (
	"bufio"
	"bytes"
	"fmt"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"log"
	"os"
	"strconv"
	"strings"
)

const configPath = ".k2-unlocked/printer_data/config/k2-unlocked-services/timelapse.cfg"

type settings struct {
	fps, seconds, shortLimit, mediumLimit, short, medium, long int
}

var defaults = settings{15, 3, 150, 900, 2, 4, 12}

func (c settings) frames(factor int) int {
	return c.fps * (factor*c.seconds + 1)
}

func (c settings) interval(total int) int {
	factor := c.short
	if total > c.mediumLimit {
		factor = c.long
	} else if total > c.shortLimit {
		factor = c.medium
	}
	return total/c.frames(factor) + 1
}

func loadSettings(root *os.Root) settings {
	data, err := bootfile.Read(root, configPath, 16<<10, false)
	if err == nil {
		var c settings
		c, err = parseSettings(data)
		if err == nil {
			return c
		}
	}
	log.Printf("using default timelapse settings: %v", err)
	return defaults
}

func parseSettings(data []byte) (settings, error) {
	c := defaults
	keys := map[string]*int{
		"output_fps": &c.fps, "minimum_duration": &c.seconds,
		"short_print_threshold": &c.shortLimit, "medium_print_threshold": &c.mediumLimit,
		"short_print_factor": &c.short, "medium_print_factor": &c.medium, "long_print_factor": &c.long,
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	section := false
	for line := 1; scanner.Scan(); line++ {
		raw, _, _ := strings.Cut(scanner.Text(), "#")
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if !section && s == "[timelapse]" {
			section = true
			continue
		}
		key, value, ok := strings.Cut(s, "=")
		key = strings.TrimSpace(key)
		dst := keys[key]
		n, err := strconv.Atoi(strings.TrimSpace(value))
		limit := 60
		if dst == &c.shortLimit || dst == &c.mediumLimit {
			limit = 1000000
		}
		if !section || !ok || dst == nil || err != nil || n < 1 || n > limit {
			return defaults, fmt.Errorf("invalid timelapse.cfg line %d", line)
		}
		*dst = n
		delete(keys, key)
	}
	if err := scanner.Err(); err != nil {
		return defaults, err
	}
	if !section || c.shortLimit >= c.mediumLimit {
		return defaults, fmt.Errorf("missing [timelapse] or unordered layer thresholds")
	}
	return c, nil
}
