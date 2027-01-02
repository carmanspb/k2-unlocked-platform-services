package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

const upgradeLog = "K2-upgrade.log"
const upgradeLogLimit = 32 << 10

// Use the existing support log. The signed RAM launcher may replace its
// contents when it begins; subsequent markers append to that same file.
// Diagnostic storage failure never changes the upgrade decision.
type firmwareDiagnostic struct {
	root    *os.Root
	stage   string
	attempt string
}

func diagnosticLine(stage, detail string) []byte {
	return []byte(fmt.Sprintf("%s K2 System: %s%s\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"), stage, detail))
}

func (d *firmwareDiagnostic) start() {
	d.stage = "firmware handoff preparation"
	d.attempt = ""
	stamp := time.Now().UTC().Format("2006-01-02 15:04:05 UTC")
	line := []byte(stamp + " K2 System: " + d.stage + "\n")
	if err := bootfile.Publish(d.root, upgradeLog, line, 0600, true); err != nil {
		log.Printf("Firmware diagnostic storage unavailable: %s", diagnosticCategory(err))
	} else {
		d.attempt = stamp
	}
}

// The signed launcher recognizes the exact first line of this attempt and
// appends to it. Without the private marker it starts its own fresh log.
func (d *firmwareDiagnostic) launcherEnv() []string {
	if d.attempt == "" {
		return nil
	}
	return []string{"K2_UPGRADE_LOG_ATTEMPT=" + d.attempt}
}

func (d *firmwareDiagnostic) record(stage, detail string) {
	d.stage = stage
	if d.attempt == "" {
		return
	}
	line := diagnosticLine(stage, detail)
	before, err := d.root.Lstat(upgradeLog)
	if err != nil || !before.Mode().IsRegular() {
		log.Printf("Firmware diagnostic storage unavailable: %s", diagnosticCategory(bootfile.ErrPrivateFile))
		return
	}
	f, err := d.root.OpenFile(upgradeLog, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		defer f.Close()
		st, e := f.Stat()
		if e != nil || !os.SameFile(before, st) || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Sys().(*syscall.Stat_t).Nlink != 1 || st.Size()+int64(len(line)) > upgradeLogLimit {
			err = bootfile.ErrPrivateFile
		} else if _, err = f.Write(line); err == nil {
			err = f.Sync()
		}
	}
	if err != nil {
		log.Printf("Firmware diagnostic storage unavailable: %s", diagnosticCategory(err))
	}
}

func (d *firmwareDiagnostic) mark(stage string) { d.record(stage, "") }

// Match only fixed, source-defined validation messages and exception classes.
// Python tracebacks may contain private filesystem paths or command arguments;
// no unrecognized text from stderr is ever written to the support log.
func handoffStderr(stderr []byte) string {
	// The terminal exception is on the last non-empty line of an ordinary
	// traceback. Emit only an exact known validation message or its class.
	line := strings.TrimSpace(string(stderr))
	if n := strings.LastIndexByte(line, '\n'); n >= 0 {
		line = line[n+1:]
	}
	switch line {
	case "ValueError: Invalid boot image", "ValueError: Wrong boot size", "ValueError: Firmware ZIP changed", "ValueError: Unsafe firmware ZIP", "ValueError: Ambiguous source slot", "ValueError: Active overlay mount disagrees with boot arguments", "ValueError: Pending firmware upgrade", "ValueError: Another kernel is loaded", "ValueError: Invalid live device tree", "ValueError: Unprotected secure firmware RAM", "ValueError: Candidate kernel not loaded", "ValueError: Cannot reset during an updater handoff", "ValueError: Kernel allocation overlaps reserved firmware RAM", "ValueError: Kernel allocation outside system RAM", "ValueError: Kernel workspace overlaps payload", "RuntimeError: kexec returned":
		return line
	}
	for _, class := range []string{"PermissionError", "FileNotFoundError", "OSError", "ValueError", "RuntimeError", "MemoryError", "subprocess.CalledProcessError", "subprocess.TimeoutExpired", "zipfile.BadZipFile"} {
		if line == class || strings.HasPrefix(line, class+":") {
			return class
		}
	}
	if len(stderr) != 0 {
		return "unclassified helper stderr (redacted)"
	}
	return ""
}

func firmwareFailure(err error, stderr []byte) string {
	category := diagnosticCategory(err)
	if errors.Is(err, invalidFirmware) {
		category = "firmware or printer-state validation rejected"
	}
	var exit *exec.ExitError
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) && errors.As(err, &exit) {
		category = fmt.Sprintf("helper exit %d", exit.ExitCode())
	}
	if classified := handoffStderr(stderr); classified != "" {
		category += ": " + classified
	}
	return category
}

func (d *firmwareDiagnostic) fail(err error, stderr []byte) {
	category := firmwareFailure(err, stderr)
	log.Printf("Firmware handoff failed at %s: %s", d.stage, category)
	d.record(d.stage, ": failed: "+category)
}
