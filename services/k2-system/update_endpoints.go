package main

import (
	"errors"
	"flag"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// Service-owned distribution settings. The installed repository still
// identifies the compatible channel and Platform version; preference only
// selects firmware offers, never the APK repository.
type updateEndpoints struct {
	apkStable, apkAlpha, apkBeta                string
	firmwareStable, firmwareAlpha, firmwareBeta string
}

func defaultUpdateEndpoints() updateEndpoints {
	return updateEndpoints{
		apkStable:      "https://k2unlocked.org/apk",
		apkAlpha:       "https://dev.k2unlocked.org/alpha",
		apkBeta:        "https://dev.k2unlocked.org/beta",
		firmwareStable: "https://k2unlocked.org/firmware/latest.json",
		firmwareAlpha:  "https://dev.k2unlocked.org/firmware/alpha/latest.json",
		firmwareBeta:   "https://dev.k2unlocked.org/firmware/beta/latest.json",
	}
}

func (e *updateEndpoints) flags(f *flag.FlagSet) {
	d := defaultUpdateEndpoints()
	f.StringVar(&e.apkStable, "apk-stable-base-url", d.apkStable, "Stable APK feed base URL")
	f.StringVar(&e.apkAlpha, "apk-alpha-base-url", d.apkAlpha, "Alpha APK feed base URL")
	f.StringVar(&e.apkBeta, "apk-beta-base-url", d.apkBeta, "Beta APK feed base URL")
	f.StringVar(&e.firmwareStable, "firmware-stable-url", d.firmwareStable, "Stable signed firmware metadata URL")
	f.StringVar(&e.firmwareAlpha, "firmware-alpha-url", d.firmwareAlpha, "Alpha signed firmware metadata URL")
	f.StringVar(&e.firmwareBeta, "firmware-beta-url", d.firmwareBeta, "Beta signed firmware metadata URL")
}

func (e updateEndpoints) args() []string {
	return []string{"-apk-stable-base-url", e.apkStable, "-apk-alpha-base-url", e.apkAlpha, "-apk-beta-base-url", e.apkBeta,
		"-firmware-stable-url", e.firmwareStable, "-firmware-alpha-url", e.firmwareAlpha, "-firmware-beta-url", e.firmwareBeta}
}

// The service flags initialize all settings; zero-valued in-process platform
// instances use the same defaults.
func (p *platform) updateSettings() updateEndpoints {
	if p.endpoints == (updateEndpoints{}) {
		return defaultUpdateEndpoints()
	}
	return p.endpoints
}

func validUpdateURL(value string) bool {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" ||
		strings.ContainsAny(value, "\\% \t\r\n?#") {
		return false
	}
	return u.Path == "" || path.Clean(u.Path) == u.Path && !strings.HasSuffix(u.Path, "/")
}

var updateChannels = []string{"stable", "alpha", "beta"}

func (e updateEndpoints) validate() error {
	for _, channel := range updateChannels {
		if !validUpdateURL(e.apkURL(channel)) || !validUpdateURL(e.firmwareURL(channel)) ||
			!strings.HasSuffix(e.firmwareURL(channel), "/latest.json") {
			return errors.New("invalid update endpoint: use HTTPS without credentials, query or fragment; firmware URLs must end in latest.json")
		}
	}
	// Legacy image-owned repository URLs remain recognizable. A configured
	// base must not change the channel identity of any such URL.
	d := defaultUpdateEndpoints()
	for _, channel := range updateChannels {
		for _, other := range updateChannels {
			if channel != other && (e.apkURL(channel) == e.apkURL(other) || e.apkURL(channel) == d.apkURL(other)) {
				return errors.New("ambiguous APK channel endpoints")
			}
			if channel != other && e.firmwareURL(channel) == e.firmwareURL(other) {
				return errors.New("ambiguous firmware channel endpoints")
			}
		}
	}
	return nil
}

var stableFeedSuffix = regexp.MustCompile(`^/v[0-9]+/armv7/Packages\.adb$`)
var testingFeedSuffix = regexp.MustCompile(`^/v(?:[0-9]+|` + platformVersionPattern + `)/armv7/Packages\.adb$`)

// Recognize both the configured and original image-owned repository bases.
// Return the channel and exact compatible suffix, never a new Platform version.
func (e updateEndpoints) installedFeed(raw string) (channel, suffix string) {
	for _, base := range []updateEndpoints{e, defaultUpdateEndpoints()} {
		for _, c := range updateChannels {
			pattern := testingFeedSuffix
			if c == "stable" {
				pattern = stableFeedSuffix
			}
			if rest, ok := strings.CutPrefix(raw, base.apkURL(c)); ok && pattern.MatchString(rest) {
				return c, rest
			}
		}
	}
	return "", ""
}

func (e updateEndpoints) apkURL(channel string) string {
	switch channel {
	case "stable":
		return e.apkStable
	case "alpha":
		return e.apkAlpha
	case "beta":
		return e.apkBeta
	}
	return ""
}

func (e updateEndpoints) firmwareURL(channel string) string {
	switch channel {
	case "stable":
		return e.firmwareStable
	case "alpha":
		return e.firmwareAlpha
	case "beta":
		return e.firmwareBeta
	}
	return ""
}
