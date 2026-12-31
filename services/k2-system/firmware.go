package main

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type firmwareRelease struct {
	Notes     string  `json:"notes,omitempty"`
	Version   string  `json:"version"`
	Platform  string  `json:"platform"`
	Kernel    string  `json:"kernel"`
	Alpine    *string `json:"alpine,omitempty"`
	Firmware  string  `json:"firmware_sha256"`
	Installer string  `json:"installer_sha256"`
	// Older APK-based images carry the assembly digest but no version file.
	Assemblies map[string]string `json:"assemblies,omitempty"`
}

type firmwareOffer struct {
	Notes    string `json:"notes,omitempty"`
	ID       string `json:"id"`
	Version  string `json:"version"`
	Platform string `json:"platform"`
	Kernel   string `json:"kernel"`
}

var firmwareVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(?:-(alpha|beta)\.([1-9][0-9]{0,8}))?$`)

const platformVersionPattern = `[0-9]+\.[0-9]+\.[0-9]+(?:-(?:alpha|beta|pre|rc)\.?[0-9]*)?`

var platformRelease = regexp.MustCompile(`^` + platformVersionPattern + `$`)
var stablePlatformRelease = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
var alpineRelease = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
var kernelRelease = regexp.MustCompile(`^[0-9][a-zA-Z0-9._+-]{0,126}$`)
var firmwareHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
var invalidFirmware = errors.New("invalid firmware release")

func versionParts(version string) ([]int, string) {
	m := firmwareVersion.FindStringSubmatch(version)
	if m == nil {
		return nil, ""
	}
	parts := make([]int, 5)
	for _, i := range []int{1, 2, 3, 5} {
		parts[i-1], _ = strconv.Atoi(m[i])
	}
	parts[3] = slices.Index([]string{"alpha", "beta", ""}, m[4])
	if m[4] == "" {
		return parts, "stable"
	}
	return parts, m[4]
}

func (r firmwareRelease) offer(preferred, installed, platformVersion, kernel, alpine string) (*firmwareOffer, error) {
	next, targetChannel := versionParts(r.Version)
	current, installedChannel := versionParts(installed)
	if next == nil || current == nil || strings.HasPrefix(r.Version, "v") ||
		!eligibleFirmwareChannel(preferred, targetChannel) ||
		!platformRelease.MatchString(platformVersion) || !platformRelease.MatchString(r.Platform) ||
		!kernelRelease.MatchString(kernel) || !kernelRelease.MatchString(r.Kernel) ||
		!firmwareHash.MatchString(r.Firmware) || !firmwareHash.MatchString(r.Installer) {
		return nil, invalidFirmware
	}
	if r.Alpine != nil && (!alpineRelease.MatchString(*r.Alpine) || !alpineRelease.MatchString(alpine)) {
		return nil, invalidFirmware
	}
	if (installedChannel == "stable" && !stablePlatformRelease.MatchString(platformVersion)) ||
		(targetChannel == "stable" && !stablePlatformRelease.MatchString(r.Platform)) {
		return nil, invalidFirmware
	}
	if slices.Compare(next, current) <= 0 {
		return nil, nil
	}
	// Stable packages retain the major-scoped feed. Only a changed Platform,
	// kernel or Alpine warrants a full reinstall; older metadata omits Alpine.
	// Testing channels publish a full firmware version only for a full image.
	sameBase := r.Alpine == nil || *r.Alpine == alpine
	if installedChannel == "stable" && targetChannel == "stable" && r.Platform == platformVersion && r.Kernel == kernel && sameBase {
		return nil, nil
	}
	return &firmwareOffer{Version: r.Version, Platform: r.Platform, Kernel: r.Kernel}, nil
}

func verifyFirmware(raw, sig, key []byte) (firmwareRelease, error) {
	var release firmwareRelease
	block, _ := pem.Decode(key)
	if block == nil {
		return release, invalidFirmware
	}
	public, err := x509.ParsePKIXPublicKey(block.Bytes)
	signer, ok := public.(*rsa.PublicKey)
	digest := sha256.Sum256(raw)
	if err != nil || !ok || signer.N.BitLen() < 2048 || rsa.VerifyPKCS1v15(signer, crypto.SHA256, digest[:], sig) != nil {
		return release, invalidFirmware
	}
	err = json.Unmarshal(raw, &release)
	return release, err
}

func fetchMetadata(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, updateHTTPError{filepath.Base(req.URL.Path), resp.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, invalidFirmware
	}
	return b, nil
}

// The reviewed offer binds all signed metadata fields except the human-readable
// release notes. The exact signed bytes remain the identity of an installation
// attempt and its staged receipt.
func firmwareOfferID(raw []byte) (string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return "", invalidFirmware
	}
	delete(fields, "notes")
	canonical, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte("k2-firmware-offer-v1\x00"), canonical...))), nil
}

func firmwareMetadataID(raw []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

type verifiedFirmware struct {
	offer    *firmwareOffer
	release  firmwareRelease
	raw, sig []byte
	channels firmwareChannels
}

func signedFirmware(ctx context.Context, url string, key []byte) (firmwareRelease, []byte, []byte, error) {
	var release firmwareRelease
	raw, err := fetchMetadata(ctx, url, 256<<10)
	if err != nil {
		return release, nil, nil, err
	}
	sig, err := fetchMetadata(ctx, url+".sig", 1024)
	if err != nil {
		return release, nil, nil, err
	}
	release, err = verifyFirmware(raw, sig, key)
	return release, raw, sig, err
}

// A missing latest.json means that channel has no published release; a present document
// with an invalid or missing signature must never be treated as absence.
func missingFirmwareMetadata(err error) bool {
	var response updateHTTPError
	return errors.As(err, &response) &&
		response.file == "latest.json" && response.status == http.StatusNotFound
}

func (p *platform) firmwareCandidate(ctx context.Context) (verifiedFirmware, error) {
	var result verifiedFirmware
	channels, err := p.firmwareChannelState()
	if err != nil {
		return result, err
	}
	return p.firmwareCandidateFor(ctx, channels)
}

func (p *platform) firmwareCandidateFor(ctx context.Context, channels firmwareChannels) (verifiedFirmware, error) {
	var result verifiedFirmware
	result.channels = channels
	channel := channels.Installed
	key, err := os.ReadFile(filepath.Join(p.etc, "apk/keys/k2-unlocked.rsa.pub"))
	if err != nil {
		return result, err
	}
	read := func(name string) (string, error) {
		b, e := os.ReadFile(filepath.Join(p.etc, "k2-unlocked", name))
		return strings.TrimSpace(string(b)), e
	}
	version, err := read("firmware-version")
	legacy := errors.Is(err, os.ErrNotExist)
	var digest string
	if legacy {
		var e error
		digest, e = read("assembly-inputs.sha256")
		if e != nil || !firmwareHash.MatchString(digest) {
			return result, invalidFirmware
		}
	} else if err != nil {
		return result, err
	}

	var candidates []verifiedFirmware
	for _, source := range []string{"stable", "beta", "alpha"} {
		eligible := eligibleFirmwareChannel(channels.Preferred, source)
		ownLegacy := legacy && source == channel
		if !eligible && !ownLegacy {
			continue
		}
		url := p.updateSettings().firmwareURL(source)
		release, raw, sig, err := signedFirmware(ctx, url, key)
		if err != nil {
			// An unpublished optional channel is not a broken signature.
			// Legacy images always require their own signed assembly map.
			if !ownLegacy && missingFirmwareMetadata(err) && (source != channel || channel == "alpha") {
				continue
			}
			return result, err
		}
		if _, targetChannel := versionParts(release.Version); targetChannel != source {
			return result, invalidFirmware
		}
		if ownLegacy {
			version = release.Assemblies[digest]
		}
		if eligible {
			candidates = append(candidates, verifiedFirmware{
				release: release, raw: raw, sig: sig, channels: channels,
			})
		}
	}
	if _, installedChannel := versionParts(version); installedChannel != channel {
		return result, invalidFirmware
	}
	osRelease, err := os.ReadFile(filepath.Join(filepath.Dir(p.etc), "usr/lib/os-release"))
	if err != nil {
		return result, err
	}
	var platformVersion string
	for _, line := range strings.Split(string(osRelease), "\n") {
		if v, ok := strings.CutPrefix(line, "K2_PLATFORM_VERSION="); ok {
			platformVersion = strings.Trim(v, "\"")
		}
	}
	kernel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return result, err
	}
	var alpine string
	for _, candidate := range candidates {
		if candidate.release.Alpine != nil {
			data, err := os.ReadFile(filepath.Join(p.etc, "alpine-release"))
			if err != nil {
				return result, err
			}
			alpine = strings.TrimSpace(string(data))
			break
		}
	}
	var best []int
	for _, candidate := range candidates {
		release := candidate.release
		offer, err := release.offer(channels.Preferred, version, platformVersion, strings.TrimSpace(string(kernel)), alpine)
		if err != nil {
			return verifiedFirmware{}, err
		}
		if offer == nil {
			continue
		}
		parts, _ := versionParts(release.Version)
		if best != nil && slices.Compare(parts, best) <= 0 {
			continue
		}
		if encoded, e := json.Marshal(release.Notes); e == nil && len(encoded) < 48000 {
			offer.Notes = release.Notes
		}
		offer.ID, err = firmwareOfferID(candidate.raw)
		if err != nil {
			return verifiedFirmware{}, err
		}
		candidate.offer = offer
		result, best = candidate, parts
	}
	return result, nil
}

func (p *platform) checkFirmware(ctx context.Context) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	verified, err := p.firmwareCandidate(ctx)
	if err != nil {
		return nil, updateCheckError("Firmware", err)
	}
	return map[string]any{"release": verified.offer, "installed_channel": verified.channels.Installed,
		"preferred_channel": verified.channels.Preferred}, nil
}
