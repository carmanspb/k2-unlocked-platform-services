package main

import (
	"bufio"
	"bytes"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

const configPath = ".k2-unlocked/printer_data/config/k2-unlocked-services/timelapse.cfg"

type settings struct {
	fps, longLayerInterval, minimumPrintDuration, fallbackFrames, maxCaptureMiB, estimatedKeyframeKiB int
}

var defaults = settings{
	fps: 15, longLayerInterval: 30, minimumPrintDuration: 300,
	fallbackFrames: 105, maxCaptureMiB: 256, estimatedKeyframeKiB: 48,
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
	type option struct {
		value    *int
		min, max int
	}
	keys := map[string]option{
		"output_fps":             {&c.fps, 1, 60},
		"long_layer_interval":    {&c.longLayerInterval, 1, 3600},
		"minimum_print_duration": {&c.minimumPrintDuration, 0, 86400},
		"fallback_frames":        {&c.fallbackFrames, 1, 1000000},
		"max_capture_mib":        {&c.maxCaptureMiB, 1, 4096},
		"estimated_keyframe_kib": {&c.estimatedKeyframeKiB, 1, 2048},
		// Accept previously provisioned files. Layer stride is now always one.
		"minimum_duration":       {nil, 1, 60},
		"short_print_threshold":  {nil, 1, 1000000},
		"medium_print_threshold": {nil, 1, 1000000},
		"short_print_factor":     {nil, 1, 60},
		"medium_print_factor":    {nil, 1, 60},
		"long_print_factor":      {nil, 1, 60},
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
		opt, known := keys[key]
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if !section || !ok || !known || err != nil || n < opt.min || n > opt.max {
			return defaults, fmt.Errorf("invalid timelapse.cfg line %d", line)
		}
		if opt.value != nil {
			*opt.value = n
		}
		delete(keys, key)
	}
	if err := scanner.Err(); err != nil {
		return defaults, err
	}
	if !section {
		return defaults, fmt.Errorf("missing [timelapse]")
	}
	return c, nil
}
