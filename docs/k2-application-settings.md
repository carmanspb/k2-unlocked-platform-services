# k2-application-settings

Installs missing configuration files for the applications selected by firmware
assembly. Each row in `settings.json` names a bundled source file and its
destination. When the Config APK's version changes, the service backs up the
existing printer configurations and replaces the mapped files. Existing files
remain unchanged on ordinary restarts and files outside the mapping are never
replaced.

## Required inputs

| Input | Default location | How it is used |
| --- | --- | --- |
| File mapping | `/etc/k2-unlocked/defaults/settings.json` | Firmware assembly lists one `source` and one `target` per file to install. The service does not scan directories to discover applications. |
| Bundled default files | `/etc/k2-unlocked/defaults/` | Resolve each `source` relative to this directory. Replace `{model}` in the source with `K2Plus` or `K2Pro` from the system API. Sources without the placeholder apply to either model. |
| Bundled version | `/etc/k2-unlocked/defaults/config-version` | Optional Config APK source version, without the APK packaging revision. When absent, the service only seeds missing files. |
| Applied version | `/var/lib/k2-unlocked/application-settings/config-version` | Last successfully applied config version, stored privately on the writable rootfs. |
| Backup directory | `/mnt/UDISK/.k2-unlocked/printer_data/config/backups/` | Persistent archives of live settings and the former `config/printer/` tree. |
| Factory model | `/run/k2-unlocked/system.sock` | Connect as a client and send the version 1 `factory.model` request. This socket is required on every run, even if no source uses `{model}`. The job listens on no socket. |
| Destination directory | `/mnt/UDISK/.k2-unlocked/printer_data/config/` | Resolve each `target` relative to this fixed directory on verified UDISK. Include the destination parent directories in the data layout manifest. |

For example, firmware assembly can provide this file mapping.

```json
[
  {"source": "klipper/{model}.cfg", "target": "printer.cfg"},
  {"source": "moonraker/moonraker.conf", "target": "moonraker.conf"}
]
```

On a K2 Plus, the first row copies
`/etc/k2-unlocked/defaults/klipper/K2Plus.cfg` to
`/mnt/UDISK/.k2-unlocked/printer_data/config/printer.cfg`
if that destination is missing. Before provisioning, the service archives and
moves existing files from the former `config/printer/` tree. On startup or
an APK settings hook, it moves published `.tar.gz` archives from the former
`printer_data/backups/` directory into `printer_data/config/backups/`. It
checks all names for conflicts first and leaves unrelated files in place.
If an old file and its new destination both exist, migration stops before
moving any config files. Resolve the conflict using the archived and live
copies, then restart the settings service.
The target comes from the row.
The model changes only the source.

## Startup and failure behavior

1. OpenRC waits for `k2-system` and `k2-data-layout`.
2. The service requests the model, reads the mapping, and verifies the UDISK
   device. It checks each bundled source and target path before writing files.
3. If the bundled version is missing or unchanged, it creates only missing
   files. It preserves existing regular files without checking their contents.
4. If the bundled version differs from the applied version, or no applied
   version is recorded, it archives the existing `config/` tree. A fresh
   installation without existing files needs no archive.
5. It verifies the archive, then atomically replaces the mapped files. The
   existing model-specific source selection still applies. Unmapped files
   remain untouched.
   Before replacing `printer.cfg`, it reads the live Klipper `SAVE_CONFIG`
   block into memory and appends that entire block, including its header, to
   the new configuration. Saved cutter position, bed meshes, PID tuning and
   other calibration remain active without restoring a backup. Matching
   options in the new main configuration are commented out, including their
   continuation lines, so bundled defaults do not override saved values.
   The complete configuration is installed in one atomic replacement. An
   incomplete or malformed saved block stops the update before files are
   replaced. This applies to both scoped package updates and the older
   version-based installer.
   On a Config package update, it rebuilds the managed printer settings from
   the new defaults, even if individual template files have not changed.
   `printer-overrides.cfg` carries over only the supported DXC2, FlowTech and
   Cartographer include selections and a valid explicit side-panel RFID
   setting. `cartographer.cfg` carries over the four supported editable
   fields: `x_offset`, `y_offset`, `mesh_min` and `mesh_max`. Other fields use
   the new model defaults. Invalid or ambiguous settings use bundled defaults; the four Cartographer
   fields are transferred together as a validated geometry tuple.
   Arbitrary custom overrides are not migrated; the verified upgrade backup
   retains the previous files for manual review. Ordinary boots with unchanged
   packages do not rewrite existing settings. A missing file receives the
   current model's defaults.
6. It records the applied version on rootfs after every mapped file is installed.

## Firmware upgrades

The RAM updater can run `k2-application-settings -merge-settings <filename>
-merge-template <template>` with a verified archived printer file on standard
input. The supported filenames are `printer.cfg`, `printer-overrides.cfg` and
`cartographer.cfg`. The same preservation rules as Config APK updates apply:
Klipper autosave, supported hardware selections and the editable Cartographer
geometry. Arbitrary custom settings remain in the full backup.

The helper reads no device settings and writes only merged file bytes to
standard output. Empty output means the target defaults are sufficient. An
invalid template, oversized input or malformed SAVE_CONFIG block results in
an error. The legacy `-merge-printer <template>` interface remains available
for older firmware bundles and merges only `printer.cfg`.

## Configuration backups

Open the `backups/` folder under Moonraker's `config` root to download archives.
Each new archive name identifies K2 Unlocked, the purpose (`before-update`),
the scope or previous version, a readable UTC date and time, and a unique
suffix. For example:
`k2-unlocked-before-update-printer-2026-12-23_18-45-01-UTC-<unique>.tar.gz`.
Existing archives keep their names. Package hooks invoke the settings service
with `-scope` when applying new defaults. The service backs up the relevant
settings before replacing an existing file.

| Scope | Archive contents |
| --- | --- |
| Printer | Top-level `.cfg` files |
| Moonraker | `moonraker.conf` |
| Other service | The affected file under `k2-unlocked-services/` |

The older version-based installer archives the whole configuration tree.
Archives exclude `config/backups/`, registration keys (`.tk`) and
`moonraker.secrets` or `.moonraker.secrets`. Symbolic links and hard-linked
files stop the backup. Only root writes to `backups/`. Verified archives
are readable by the `k2-config` group.

An update stops before any replacement if input validation or backup fails.
If a file changes during replacement or a later write fails, the completed
backup stays available, and the applied version is not advanced. An
interrupted update can leave some mapped files replaced. Retrying preserves
the existing archive and creates a separate backup before attempting the
remaining update. Inspect prior backups before recovering customised
calibration or macros. Run configuration upgrades only in an idle printer
maintenance window, and restart dependent applications after the settings
service succeeds.

The service can create the backup directory before the first reboot after
an APK upgrade. Other destination directories must already exist. When
migrating the older Creality Bridge settings to `config/k2-unlocked-services/`,
the service verifies a backup before moving the previous JSON file. A conflicting destination stops migration;
unknown files remain in their old directories for review.

The camera package provides `camera/K2Plus.cfg` and `camera/K2Pro.cfg`.
The installer selects the factory model and writes
`k2-unlocked-services/camera.cfg`. It leaves old camera JSON files untouched.
The package manifest `manifests/camera.json` still uses JSON for the mapping.

The recorder package provides `timelapse/timelapse.cfg`. The installer creates
`k2-unlocked-services/timelapse.cfg` only when missing and preserves existing
edits across updates. See [Native timelapse](k2-timelapse.md) for tuning.

The Print Watch package provides `print-watch/print-watch.cfg`. When the
bundled default changes, the installer replaces the managed
`k2-unlocked-services/print-watch.cfg` and transfers the three valid existing
detector switches: `enabled`, `failed_print_enabled`, and
`no_extrusion_enabled`. Explicit empty values for
`failed_print_threshold_capture_dir` and `bed_debris_alert_capture_dir`
also carry forward, so opting out of local evidence collection remains
effective. Missing, invalid or duplicate settings use the bundled default.
Nonempty custom capture paths, thresholds and retention settings are not
transferred. The earlier
threshold-only migration remains unchanged. See [Print Watch](k2-print-watch.md).

Use `udisk_device` in `/etc/conf.d/k2-application-settings` to select a
different block device. For direct invocation, `-defaults`, `-socket`,
`-mount`, and `-device` override input locations.

See [data layout](k2-data-layout.md) and the [system API](k2-system.md).
