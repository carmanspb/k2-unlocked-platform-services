package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/command"
)

func TestFirmwareHandoffDiagnosticEarlyFailure(t *testing.T) {
	for _, stage := range []string{"missing", "pending", "invalid", "ram"} {
		t.Run(stage, func(t *testing.T) {
			w := t.TempDir()
			root, err := os.OpenRoot(w)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			p := platform{runtime: t.TempDir(), etc: t.TempDir(), mount: w}
			var expected, category string
			switch stage {
			case "missing":
				expected, category = "open verified firmware stage", "required resource missing"
			default:
				if err = root.Mkdir(firmwareFolder, 0700); err != nil {
					t.Fatal(err)
				}
				if err = root.WriteFile(firmwareFolder+"/installer.cpio.gz", []byte("invalid signed artifact"), 0600); err != nil {
					t.Fatal(err)
				}
				switch stage {
				case "pending":
					if err = root.WriteFile(firmwareFolder+"/pending.json", nil, 0600); err != nil {
						t.Fatal(err)
					}
					expected, category = "check pending firmware trial", "firmware or printer-state validation rejected"
				case "invalid":
					expected, category = "verify and prepare signed RAM installer", "firmware or printer-state validation rejected"
				case "ram":
					p.runtime = filepath.Join(p.runtime, "missing")
					expected, category = "create private RAM workspace", "required resource missing"
				}
			}
			d := firmwareDiagnostic{root: root}
			d.start()
			if err = p.handoff(t.Context(), root, verifiedFirmware{}, &d); err == nil {
				t.Fatal("invalid input accepted")
			}
			b, err := root.ReadFile(upgradeLog)
			if err != nil || !strings.Contains(string(b), "K2 System: firmware handoff preparation") || !strings.Contains(string(b), expected+": failed: "+category) {
				t.Fatalf("diagnostic %q: %v", b, err)
			}
			if strings.Contains(string(b), w) {
				t.Fatal("private path disclosed")
			}
			info, err := root.Stat(upgradeLog)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("diagnostic is not private", err)
			}
		})
	}
}

func TestFirmwareHandoffDiagnosticRedactsHelperStderr(t *testing.T) {
	_, stderr, err := command.RunWithStderr(t.Context(), 1024, nil, "sh", "-c", "printf '%s\\n' 'https://private.example/token' 'PermissionError: /some/private/path' >&2; exit 7")
	if err == nil || firmwareFailure(err, stderr) != "helper exit 7: PermissionError" {
		t.Fatal("missing helper evidence")
	}
	if got := handoffStderr([]byte("Traceback...\nValueError: Unsafe firmware ZIP\n")); got != "ValueError: Unsafe firmware ZIP" {
		t.Fatal(got)
	}
	if got := handoffStderr([]byte("ValueError: Unsafe firmware ZIP\nprivate arbitrary message")); got != "unclassified helper stderr (redacted)" {
		t.Fatal(got)
	}
	if got := firmwareFailure(errors.New("https://private.example/token"), nil); strings.Contains(got, "private") {
		t.Fatal("raw error disclosed")
	}
}

func TestFirmwareHandoffDiagnosticRejectsUnsafeLog(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	d := firmwareDiagnostic{root: root}
	d.start()
	if err := root.Remove(upgradeLog); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("other", []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("other", upgradeLog); err != nil {
		t.Fatal(err)
	}
	d.mark("cannot follow symlink")
	if b, _ := root.ReadFile("other"); string(b) != "unchanged" {
		t.Fatal("followed symlink")
	}
	if err := root.Remove(upgradeLog); err != nil {
		t.Fatal(err)
	}
	if err := root.Link("other", upgradeLog); err != nil {
		t.Fatal(err)
	}
	d.mark("cannot follow hardlink")
	if b, _ := root.ReadFile("other"); string(b) != "unchanged" {
		t.Fatal("wrote hardlinked file")
	}
	if err := root.Remove(upgradeLog); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(upgradeLog, make([]byte, upgradeLogLimit), 0600); err != nil {
		t.Fatal(err)
	}
	d.mark("cannot exceed cap")
	if st, _ := root.Stat(upgradeLog); st.Size() != upgradeLogLimit {
		t.Fatal("log exceeded cap")
	}
}

func TestFirmwareHandoffDiagnosticCannotAppendUnestablishedAttempt(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile(upgradeLog, []byte("old attempt"), 0600); err != nil {
		t.Fatal(err)
	}
	d := firmwareDiagnostic{root: root}
	d.mark("not initialized")
	if b, _ := root.ReadFile(upgradeLog); string(b) != "old attempt" {
		t.Fatal("misattributed old log")
	}
	if d.launcherEnv() != nil {
		t.Fatal("unestablished attempt passed to helper")
	}
	d.start()
	if d.attempt == "" || len(d.launcherEnv()) != 1 {
		t.Fatal("current attempt missing")
	}
	if b, _ := root.ReadFile(upgradeLog); !strings.HasPrefix(string(b), d.attempt+" K2 System: firmware handoff preparation\n") {
		t.Fatal("marker mismatch")
	}
}

func TestFirmwareHandoffDiagnosticTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, stderr, err := command.RunWithStderr(ctx, 1024, nil, "sleep", "10")
	if err == nil || !strings.HasPrefix(firmwareFailure(err, stderr), "operation timed out") {
		t.Fatal("timeout not identified", err)
	}
}
