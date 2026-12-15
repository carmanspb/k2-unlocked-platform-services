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
| Backup directory | `/mnt/UDISK/.k2-unlocked/printer_data/backups/` | Persistent archives of live settings and the former `config/printer/` tree. |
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
moves existing files from the former `config/printer/` tree. It also moves
existing archives from `config/backups/` to `printer_data/backups/`.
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
   Existing `cartographer.cfg` and `printer-overrides.cfg`
   are preserved because they contain printer-local hardware settings and
   calibration. A missing Cartographer file is installed from the current
   model's bundled profile.
6. It records the applied version on rootfs after every mapped file is installed.
7. If the mapping includes `cfs.cfg`, the service checks whether Klipper
   needs its initial CFS slot profiles.

Each backup has a UTC timestamp, the previous version (or `unrecorded`), and a
unique suffix. Its `.tar.gz` archive contains paths relative to the config
directory, such as `config/printer.cfg`. The backup is group-readable
by the configured config group and remains available over SSH. The service does not follow symbolic links when backing up or
replacing files; a conflicting or unsupported entry aborts the update.

An update stops before any replacement if input validation or backup fails.
If a file changes during replacement or a later write fails, the completed
backup stays available, and the applied version is not advanced. An
interrupted update can leave some mapped files replaced. Retrying preserves
the existing archive and creates a separate backup before attempting the
remaining update. Inspect prior backups before recovering customised
calibration or macros. Run configuration upgrades only in an idle printer
maintenance window, and restart dependent applications after the settings
service succeeds.

The service does not create destination directories. Before provisioning
native service settings in `config/k2-unlocked-services/`, it verifies a backup
and moves known files from the former `touchscreen/`, `camera/`, and
`creality-bridge/` directories. A conflicting destination stops migration;
unknown files remain in their old directories for review.

Use `udisk_device` in `/etc/conf.d/k2-application-settings` to select a
different block device. For direct invocation, `-defaults`, `-socket`,
`-mount`, and `-device` override input locations.

### Creality CFS slot profiles

An assembled image provides the Klipper-owned
`/mnt/UDISK/.k2-unlocked/printer_data/state/` directory. If the layout omits
that directory, the service skips the import. When the directory exists and
`filament_box.json` is absent, the service reads `/mnt/UDISK/creality/userdata/box/material_box_info.json`.
It imports saved material, color, brand, and name for each populated slot
with a valid CFS identity. Klipper identifies these profiles by the box
identity and its local slot, so the profiles follow the box if its address
changes. The stock file is read-only for this operation.

If there are no usable profiles, startup leaves the destination absent.
An unreadable or malformed stock file is optional and startup continues.
Failure to publish converted profiles is a startup error. An existing
regular state file always takes precedence.

See [data layout](k2-data-layout.md) and the [system API](k2-system.md).
