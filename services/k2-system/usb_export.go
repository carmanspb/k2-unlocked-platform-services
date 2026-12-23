package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func (p *platform) usbLogs(ctx context.Context, input struct{ ID string }) (any, error) {
	return p.writeUSBExport(ctx, input.ID, "logs.zip", func(output io.Writer) error {
		cmd := exec.CommandContext(ctx, "/usr/bin/k2-logs")
		cmd.WaitDelay = 2 * time.Second
		return streamLogArchive(cmd, output)
	})
}

func streamLogArchive(cmd *exec.Cmd, output io.Writer) error {
	// ZIP stdout goes straight to USB; never capture the archive in RAM or on UDISK.
	cmd.Stdout = output
	if err := cmd.Run(); err != nil {
		return operationError{"logs_failed", "Could not collect and save the logs. Check the USB drive and installed firmware, then try again."}
	}
	return nil
}

func (p *platform) usbExportDestination(id string) (*os.Root, func() error, error) {
	drive, err := p.selectedDrive(id)
	if err != nil {
		return nil, nil, err
	}
	if !drive.Mounted {
		return nil, nil, operationError{"drive_unmounted", "Mount the USB drive before exporting files."}
	}
	dest, err := os.OpenRoot(p.usbMount)
	if err != nil {
		return nil, nil, err
	}
	// The caller owns the verified directory handle.
	opened, err := dest.Stat(".")
	if err != nil {
		dest.Close()
		return nil, nil, err
	}
	check := func() error {
		verified, err := p.selectedDrive(id)
		if err != nil {
			return err
		}
		mounted, err := os.Stat(p.usbMount)
		if err != nil || !verified.Mounted || !os.SameFile(opened, mounted) {
			return errors.New("USB mount changed while exporting")
		}
		mounts, err := verified.mounts()
		if err != nil {
			return err
		}
		for _, mount := range mounts {
			if mount.path == p.usbMount && mount.device == devID(opened.Sys().(*syscall.Stat_t).Dev) {
				return nil
			}
		}
		return errors.New("USB destination did not match the verified drive")
	}
	if err := check(); err != nil {
		dest.Close()
		return nil, nil, err
	}

	return dest, check, nil
}

type usbExportWriter struct {
	ctx   context.Context
	file  *os.File
	check func() error
	total int64
}

func (w *usbExportWriter) Write(data []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if w.total+int64(len(data)) > 512<<20 {
		return 0, operationError{"file_too_large", "The file is too large to export. The limit is 512 MiB."}
	}
	// Keep the original 4 MiB mount checks without rescanning sysfs for every ZIP header.
	if w.total == 0 || w.total/(4<<20) != (w.total+int64(len(data)))/(4<<20) {
		if err := w.check(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(data)
	w.total += int64(n)
	return n, err
}

func (p *platform) writeUSBExport(ctx context.Context, id, name string, produce func(io.Writer) error) (any, error) {
	if !exportName.MatchString(name) {
		return nil, operationError{"invalid_params", "Choose a supported file to export."}
	}
	dest, check, err := p.usbExportDestination(id)
	if err != nil {
		return nil, err
	}
	defer dest.Close()
	return saveUSBExport(ctx, dest, name, check, produce)
}

func saveUSBExport(ctx context.Context, dest *os.Root, name string, check func() error, produce func(io.Writer) error) (any, error) {
	pending := "K2-" + rand.Text() + ".part"
	file, err := dest.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	// Also remove a renamed archive if the final sync or mount verification fails.
	cleanup := pending
	defer func() {
		if cleanup != "" {
			_ = dest.Remove(cleanup)
		}
	}()
	writer := &usbExportWriter{ctx: ctx, file: file, check: check}
	if err := produce(writer); err != nil {
		return nil, err
	}
	if err := errors.Join(ctx.Err(), file.Sync(), file.Close(), check()); err != nil {
		return nil, err
	}
	final := "K2-" + rand.Text() + "-" + name
	if err := dest.Rename(pending, final); err != nil {
		return nil, err
	}
	cleanup = final
	if err := syncUSBExport(dest, check); err != nil {
		return nil, err
	}
	cleanup = ""
	return map[string]any{"name": final, "bytes": writer.total}, nil
}

func syncUSBExport(dest *os.Root, check func() error) error {
	dir, err := dest.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return errors.Join(dir.Sync(), check())
}
