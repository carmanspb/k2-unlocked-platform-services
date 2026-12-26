# k2-data-layout

Checks and repairs the storage layout declared by the firmware build. The
ARMv7 package installs the [default layout](../services/k2-data-layout/layout.json)
at `/etc/k2-unlocked/data-layout.json`. Supply another JSON file to reuse
the same binary with a different layout.

## Layout file

All paths are relative to the verified UDISK mount, normally `/mnt/UDISK`.
List every parent directory. The service orders parents before children.

| Field | What to declare | What the service verifies |
| --- | --- | --- |
| `directories` | Managed directories under `.k2-unlocked`, including the root itself. Each entry takes `path` and a four-digit octal `mode`. Use optional `uid` and `gid` fields for numeric ownership and `application` to let `layout_applications` select the entry. Entries without ownership fields use the OpenRC layout defaults. | Creates missing directories and corrects mode and ownership. Setgid modes such as `2770` are supported. |
| `shared_directories` | Paths outside `.k2-unlocked` that remain on the same mount. | Creates missing directories with mode `0755`, subject to the process umask. Leaves the permissions and ownership of existing shared directories in place unless explicitly listed in `shared_directory_permissions`. Never changes their contents. Stops if a shared path is a file or symlink. |
| `shared_directory_permissions` | Optional entries with a declared shared `path`, four-digit octal `mode`, named `user`, and named `group`. | Repairs ownership and mode on the named directory only. Existing files and subdirectories retain their ownership and permissions. |
| `links` | A managed `path` and a `target` listed in `shared_directories`. | Creates or corrects the symlink to the absolute path under the verified mount. |

For example, the following layout prepares a shared G-code directory and
exposes it inside the managed tree. Set `web_selection=false` when using
this minimal layout.

```json
{
  "directories": [
    {"path": ".k2-unlocked", "mode": "0755"},
    {"path": ".k2-unlocked/printer_data", "mode": "0755"}
  ],
  "shared_directories": ["printer_data", "printer_data/gcodes"],
  "links": [
    {"path": ".k2-unlocked/printer_data/gcodes", "target": "printer_data/gcodes"}
  ]
}
```

That link resolves to `/mnt/UDISK/printer_data/gcodes` on a default mount.

The assembled layout repairs the shared G-code directory to `root:klipper` and
the timelapse directory to `root:moonraker` on every boot. Both use mode
`2775` so Moonraker can write new files. Existing files retain their permissions.

For an image that runs [application settings](k2-application-settings.md),
also declare its destination root and each parent directory needed by
`settings.json`.

On assembled firmware, the layout prepares
`/mnt/UDISK/.k2-unlocked/system/creality-bridge-state/` for Creality Bridge.
The private temporary directory is
`/mnt/UDISK/.k2-unlocked/scratch/creality-bridge/`, owned by the Bridge
service with mode `0700`. It stages LAN uploads, Cloud downloads and decoded
G-code, and Cloud timelapse uploads. Data Layout repairs the directory each
boot; Bridge holds an exclusive process lock, removes only its abandoned
staging files at startup, and deletes completed transfers. Its aggregate
staging reservation is bounded to 768 MiB, with 16 MiB of free space retained.
State and registration remain outside temporary storage.

The Bridge configuration sets `temporary_directory` under `[bridge]`.
An explicit `[lan] upload_directory` continues to override LAN staging only.
Install the matching Bridge update before expecting cleanup and budget
management; this layout change alone only provisions ownership and mode.

## Startup and repair

OpenRC starts this one-shot after `localmount`. The job validates the
manifest before attempting repair. It matches the open mount to the
expected block device and checks for a writable ext4 mount. It retries
up to ten times, one second apart by default.

The job repairs managed directories in place. If a file or symlink
blocks a managed directory, or a file or directory blocks a managed link,
it renames the conflicting entry with a `.k2-preserved-…` suffix before
repairing that path. Existing printer settings and backups remain on disk.
Paths removed from the manifest are left in place. The job exits nonzero
if verification or repair fails.

Web selection is a separate boot step. When enabled, the job reads
`.k2-unlocked/system/platform/web-current`, defaults to Fluidd, and
publishes the selected web root at `/run/k2-unlocked/web/current`.
Include `.k2-unlocked/system/platform` in the layout and leave
`web-current` to the web selection step.

The assembled layout creates `printer_data/config/backups/` as
`root:k2-config` with mode `3770`. Klipper and Moonraker write their
configuration backups here. The setgid bit assigns new entries to
`k2-config`, and the sticky bit protects entries from removal by other
service accounts. [K2 Application Settings](k2-application-settings.md)
publishes verified archives with mode `0640` for Moonraker to read.

## OpenRC and sockets

Set these values in `/etc/conf.d/k2-data-layout`.

| Setting | Purpose |
| --- | --- |
| `layout_manifest` | Path to the layout JSON. Maps to `-layout`. |
| `layout_uid`, `layout_gid` | Owner and group applied to managed directories. Both default to 0. |
| `layout_applications` | Comma-separated application tags to include. If unset, includes all tags in the manifest. An empty value skips all tagged entries. |
| `udisk_device` | Expected block device. Defaults to `/dev/mmcblk0p14`. |
| `web_selection` | Set to `false` for images without a web client. |

The job requires no socket. Dependent services wait for its OpenRC result.
For direct invocation, use `-mount`, `-device`, `-attempts`, and
`-interval` to override mount verification settings.

## Firmware tools

After verifying UDISK, the service restores missing or outdated copies of
`k2-switch.py` and `k2-cleanup.py` under `.k2-unlocked/tools` from the
installed image. It rejects unsafe paths and logs failures without blocking
startup. The copies support manual recovery from either firmware.
