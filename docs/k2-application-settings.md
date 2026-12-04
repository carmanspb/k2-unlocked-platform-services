# k2-application-settings

Installs missing configuration files for the applications chosen by firmware
assembly. Each row in the build's `settings.json` names the exact source
file and destination. Existing regular files keep their contents and
permissions, including files installed on an earlier boot.

## Required inputs

| Input | Default location | How it is used |
| --- | --- | --- |
| File mapping | `/etc/k2-unlocked/defaults/settings.json` | Firmware assembly lists one `source` and one `target` per file to install. The service does not scan directories to discover applications. |
| Bundled default files | `/etc/k2-unlocked/defaults/` | Resolve each `source` relative to this directory. Replace `{model}` in the source with `K2Plus` or `K2Pro` from the system API. Sources without the placeholder apply to either model. |
| Factory model | `/run/k2-unlocked/system.sock` | Connect as a client and send the version 1 `factory.model` request. This socket is required on every run, even if no source uses `{model}`. The job listens on no socket. |
| Destination directory | `/mnt/UDISK/.k2-unlocked/printer_data/config/printer/` | Resolve each `target` relative to this fixed directory on verified UDISK. Include the destination parent directories in the data layout manifest. |

For example, firmware assembly can provide this file mapping.

```json
[
  {"source": "klipper/{model}.cfg", "target": "klipper/printer.cfg"},
  {"source": "moonraker/moonraker.conf", "target": "moonraker/moonraker.conf"}
]
```

On a K2 Plus, the first row copies
`/etc/k2-unlocked/defaults/klipper/K2Plus.cfg` to
`/mnt/UDISK/.k2-unlocked/printer_data/config/printer/klipper/printer.cfg`
if that destination is missing. The target comes from the row.
The model changes only the source.

## Startup and failure behavior

1. OpenRC waits for `k2-system` and `k2-data-layout`.
2. The job requests the model, reads the mapping, and verifies the UDISK device.
3. It checks every source and the mapping before writing the first file.
4. It publishes missing files atomically. It skips existing regular files
   and fails on conflicting paths such as directories or symbolic links.
5. If the mapping includes `klipper/cfs.cfg`, check whether Klipper needs
   its initial CFS slot profiles.

A failed run can leave files it already published. A later run skips them.
The job does not create destination directories.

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
