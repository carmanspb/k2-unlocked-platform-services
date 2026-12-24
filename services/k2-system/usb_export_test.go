package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveUSBLogArchive(t *testing.T) {
	directory := t.TempDir()
	dest, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	var content bytes.Buffer
	archive := zip.NewWriter(&content)
	member, _ := archive.Create("summary.txt")
	_, _ = io.WriteString(member, "Groups: all\n")
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	result, err := saveUSBExport(t.Context(), dest, "logs.zip", func() error { return nil }, func(output io.Writer) error {
		_, err := io.Copy(output, bytes.NewReader(content.Bytes()))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	exported := result.(map[string]any)
	name := exported["name"].(string)
	if !strings.HasSuffix(name, "-logs.zip") || exported["bytes"] != int64(content.Len()) {
		t.Fatalf("result: %v", result)
	}
	files, _ := os.ReadDir(directory)
	if len(files) != 1 || files[0].Name() != name {
		t.Fatalf("leftover files: %v", files)
	}
	saved, err := zip.OpenReader(filepath.Join(directory, name))
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	if len(saved.File) != 1 || saved.File[0].Name != "summary.txt" {
		t.Fatalf("archive: %v", saved.File)
	}
}

func TestUSBExportFailureCleansPartialAndFinalFiles(t *testing.T) {
	for _, failure := range []string{"collector", "unplug", "cancel", "final_check", "size_limit"} {
		t.Run(failure, func(t *testing.T) {
			directory := t.TempDir()
			dest, err := os.OpenRoot(directory)
			if err != nil {
				t.Fatal(err)
			}
			defer dest.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checks := 0
			check := func() error {
				checks++
				if failure == "unplug" || (failure == "final_check" && checks == 3) {
					return errors.New("drive removed")
				}
				return nil
			}
			_, err = saveUSBExport(ctx, dest, "logs.zip", check, func(output io.Writer) error {
				if failure == "cancel" {
					cancel()
				}
				if failure == "size_limit" {
					output.(*usbExportWriter).total = 512 << 20
				}
				if _, err := output.Write([]byte("partial ZIP")); err != nil {
					return err
				}
				if failure == "collector" {
					return errors.New("collector failed")
				}
				return nil
			})
			if err == nil {
				t.Fatal("export succeeded")
			}
			files, _ := os.ReadDir(directory)
			if len(files) != 0 {
				t.Fatalf("leftover files: %v", files)
			}
		})
	}
}

func TestCollectorProcessFailureAndCancellation(t *testing.T) {
	for _, command := range []string{"printf partial; exit 1", "exec sleep 30"} {
		t.Run(command, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			var output bytes.Buffer
			err := streamLogArchive(exec.CommandContext(ctx, "/bin/sh", "-c", command), &output)
			if err == nil {
				t.Fatal("failed collector succeeded")
			}
			if command == "printf partial; exit 1" && output.String() != "partial" {
				t.Fatal("did not exercise partial output")
			}
		})
	}
}

func TestUSBLogsRequiresVerifiedDriveBeforeCollector(t *testing.T) {
	var p platform
	if _, err := p.usbLogs(t.Context(), struct{ ID string }{"missing"}); err == nil {
		t.Fatal("accepted missing USB drive")
	}
}
