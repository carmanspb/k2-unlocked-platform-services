package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const firmwareFolder = ".k2-firmware-update"

type firmwareRequest struct {
	ID string `json:"release_id"`
}
type firmwareProgress struct {
	ID        string `json:"release_id,omitempty"`
	Stage     string `json:"stage"`
	Installed string `json:"installed_channel,omitempty"`
	Preferred string `json:"preferred_channel,omitempty"`
}
type firmwareJob struct {
	mu       sync.Mutex
	progress firmwareProgress
}

func (j *firmwareJob) set(id, stage string) firmwareProgress {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.progress = firmwareProgress{ID: id, Stage: stage}
	return j.progress
}
func (p *platform) firmwareStatus(context.Context) (any, error) {
	p.firmware.mu.Lock()
	progress := p.firmware.progress
	p.firmware.mu.Unlock()
	root, err := p.openFirmwarePreference()
	if err != nil {
		return progress, nil
	}
	defer root.Close()
	if progress.Stage == "" {
		progress, err = p.stagedFirmware(root)
		if err != nil {
			return progress, err
		}
	}
	if feed, err := p.feed(); err == nil {
		installed, _ := p.updateSettings().installedFeed(feed)
		if selection, err := readFirmwarePreference(root, installed); err == nil {
			progress.Installed, progress.Preferred = selection.Installed, selection.Preferred
		}
	}
	return progress, nil
}

// Reconstruct the download status after K2 System restarts. Installation
// must independently recheck both payloads before the handoff.
func (p *platform) stagedFirmware(root *os.Root) (firmwareProgress, error) {
	dir, err := bootfile.OpenDir(root, firmwareFolder)
	if errors.Is(err, os.ErrNotExist) {
		return firmwareProgress{}, nil
	}
	if err != nil {
		return firmwareProgress{}, err
	}
	defer dir.Close()
	raw, err := bootfile.Read(dir, "latest.json", 256<<10, false)
	if err != nil {
		return firmwareProgress{}, err
	}
	sig, err := bootfile.Read(dir, "latest.json.sig", 1024, false)
	if err != nil {
		return firmwareProgress{}, err
	}
	key, err := os.ReadFile(filepath.Join(p.etc, "apk/keys/k2-unlocked.rsa.pub"))
	if err != nil {
		return firmwareProgress{}, err
	}
	if _, err = verifyFirmware(raw, sig, key); err != nil {
		return firmwareProgress{}, err
	}
	return firmwareProgress{ID: fmt.Sprintf("%x", sha256.Sum256(raw)), Stage: "staged"}, nil
}

// Bind the selected ID to the latest eligible signed release, at admission
// and again before handing off any upgrade.
func (p *platform) selectedFirmware(ctx context.Context, req firmwareRequest) (verifiedFirmware, error) {
	candidate, err := p.firmwareCandidate(ctx)
	if err != nil || candidate.offer == nil || candidate.offer.ID != req.ID {
		return verifiedFirmware{}, operationError{"stale", "Check for firmware updates again."}
	}
	return candidate, nil
}

func (p *platform) stageFirmware(ctx context.Context, req firmwareRequest) (any, error) {
	return p.beginFirmware(ctx, req, false)
}
func (p *platform) beginFirmware(ctx context.Context, req firmwareRequest, install bool) (any, error) {
	if !firmwareHash.MatchString(req.ID) {
		return nil, operationError{"invalid_params", "Choose a firmware release."}
	}
	lock, err := p.packageLock()
	if err != nil {
		return nil, err
	}
	accepted := false
	defer func() {
		if !accepted {
			lock.Close()
		}
	}()
	if p.activeHardwareDraft() != nil {
		return nil, operationError{"busy", "Finish or discard pending hardware changes before updating."}
	}
	status, err := p.prepareUpdate(ctx, true)
	if err != nil {
		return nil, err
	}
	if install {
		if err := firmwareFilamentCheck(status); err != nil {
			return nil, err
		}
	}
	candidate, err := p.selectedFirmware(ctx, req)
	if err != nil {
		return nil, err
	}
	root, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, operationError{"storage", "Update storage is unavailable."}
	}
	existing, err := p.stagedFirmware(root)
	if err != nil {
		root.Close()
		return nil, operationError{"storage", "A firmware download already exists."}
	}
	if existing.ID != "" {
		if err = p.checkOrdinaryFirmwareStage(root); err != nil {
			root.Close()
			return nil, err
		}
		if existing.ID != req.ID {
			// The newly selected signed offer is current; the old ordinary
			// download is superseded. Never retire pending recovery data.
			var retired bool
			retired, err = p.retireOrdinaryFirmwareStage(root)
			if err != nil || !retired {
				root.Close()
				return nil, operationError{"storage", "Could not replace the stale firmware download."}
			}
			if err = cleanRetired(root); err != nil {
				root.Close()
				return nil, err
			}
			existing = firmwareProgress{}
		} else if !install {
			root.Close()
			return p.firmware.set(req.ID, "staged"), nil
		}
	}
	accepted = true
	progress := p.firmware.set(req.ID, "downloading")
	go func() {
		defer lock.Close()
		defer root.Close()
		work, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		if existing.ID == "" {
			if err := candidate.stage(work, root); err != nil {
				p.firmware.set(req.ID, "failed")
				return
			}
		}
		if install {
			p.firmware.set(req.ID, "preparing")
			// Any eligible channel may advance during the download. Do not
			// substitute another image or bypass a changed selection.
			if _, err := p.selectedFirmware(work, req); err != nil {
				p.firmware.set(req.ID, "failed")
				return
			}
			if err := p.handoff(work, root, candidate); err != nil {
				p.firmware.set(req.ID, "failed")
			}
			return
		}
		p.firmware.set(req.ID, "staged")
	}()
	return progress, nil
}

func (v verifiedFirmware) stage(ctx context.Context, root *os.Root) error {
	handle, err := root.Open(".")
	if err != nil {
		return err
	}
	defer handle.Close()
	var fs syscall.Statfs_t
	if err = syscall.Fstatfs(int(handle.Fd()), &fs); err != nil {
		return err
	}
	if uint64(fs.Bavail)*uint64(fs.Bsize) < (384+64+32)<<20 {
		return errors.New("insufficient firmware staging space")
	}
	tmp := ".k2-download-" + rand.Text()
	if err = root.Mkdir(tmp, 0700); err != nil {
		return err
	}
	defer root.RemoveAll(tmp)
	dir, err := bootfile.OpenDir(root, tmp)
	if err != nil {
		return err
	}
	defer dir.Close()
	base := "https://github.com/carmanspb/k2-unlocked/releases/download/v" + v.release.Version + "/"
	if err = downloadFirmware(ctx, dir, base+"k2-unlocked-v"+v.release.Version+".zip", "firmware.zip", v.release.Firmware, 384<<20); err != nil {
		return err
	}
	// The Platform handoff still expects installer.cpio.gz inside the staging directory.
	if err = downloadFirmware(ctx, dir, base+"updater.cpio.gz", "installer.cpio.gz", v.release.Installer, 64<<20); err != nil {
		return err
	}
	if err = bootfile.Publish(dir, "latest.json.sig", v.sig, 0600, false); err != nil {
		return err
	}
	if err = bootfile.Publish(dir, "latest.json", v.raw, 0600, false); err != nil {
		return err
	}
	if err = root.Rename(tmp, firmwareFolder); err != nil {
		return err
	}
	return handle.Sync()
}

func downloadFirmware(ctx context.Context, dir *os.Root, url, name, digest string, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 2 || req.URL.Scheme != "https" || req.URL.Host != "release-assets.githubusercontent.com" || req.URL.User != nil {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > limit {
		return invalidFirmware
	}
	file, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, limit+1))
	if err == nil && (n == 0 || n > limit || fmt.Sprintf("%x", hash.Sum(nil)) != digest) {
		err = invalidFirmware
	}
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}
