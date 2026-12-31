# k2-system

Serves firmware identity and local platform controls for trusted clients.
OpenRC starts it early and keeps it running until shutdown. Factory identity
is read from eMMC, then cached for the process lifetime after successful
validation. Requests that change persistent state verify UDISK on demand.

## Local API

Clients connect to the Unix stream socket at
`/run/k2-unlocked/system.sock`. Application settings and network setup
use it at boot. The root-owned socket has mode
`0660`. Set `socket_gid` in `/etc/conf.d/k2-system` to give a trusted
local client group access. This group can read the serial and invoke
privileged operations.

Moonraker uses a separate socket at
`/run/k2-unlocked/moonraker-services.sock`. Set `service_socket_gid` to
the `moonraker` group. On this socket, `service.get` and `service.set`
use the `moonraker_services` list, and `service.set` permits start, stop,
and restart. Host controls use `system.reboot` and `system.shutdown` on
the same socket, with the same confirmation, busy-printer, pending-calibration,
and software-update checks as the general API. The socket also accepts timelapse settings and exposes
Print Watch settings when `k2-print-watch` is on that list. The general
socket uses the separate `approved_services` list.

The general socket also exposes `print_watch.get` and `print_watch.set` for
older touchscreen builds. Current builds use the
[Print Watch control socket](k2-print-watch.md#feature-switches-and-failed-print-monitoring).
K2 System forwards the arguments through Moonraker and returns the Print Watch
agent's result. Print Watch owns feature validation,
availability, and state. The `print-watch-agent`, `print-watch-feature-method`,
and `print-watch-enabled-method` startup flags select the agent and method
names when they differ from Print Watch's config.

Send one newline-terminated JSON object with `version: 1` and a
`method` from the table. Include a `params` object for methods that take
parameters. The server sends one line with `result` or
`error.code` and `error.message`, then closes the connection.

```json
{"version":1,"method":"factory.hostname"}
```

```json
{"result":{"hostname":"K2Plus-65DF"}}
```

Requests are capped at 16 KiB and responses at 64 KiB. The daemon accepts
up to eight simultaneous connections with bounded read, operation, and
write times. State changes and Wi-Fi scans share a lock. A concurrent operation that
needs the lock can receive `busy`. OpenRC sends startup and operation failures to
syslog under the `k2-system` tag. Diagnostics record registered method names,
error codes, and safe failure categories. Wi-Fi connection errors also record
the failing stage, such as saved profile validation. Credentials, request
parameters, backend response contents, and raw backend errors are not logged.

`wifi.connect` returns `wrong_password` when the supplicant reports a suspected
key mismatch for the selected network. An association timeout returns
`not_connected`.

| Method | Parameters | Result or effect | Source and lifetime |
| --- | --- | --- | --- |
| `factory.model` | None | Returns `model`, such as `K2Plus`. | Factory eMMC identity cached for the life of the process. |
| `factory.serial` | None | Returns the 14-character `serial` to authorized local clients. | Factory eMMC identity cached for the life of the process. |
| `factory.hostname` | None | Returns `hostname`, such as `K2Plus-65DF`. | Derived from cached factory identity. On identity failure, reads the fallback from `/etc/hostname` on request. |
| `system.reboot` | `confirm: true` | Requests a full system reboot and returns `accepted: true` when the reboot command succeeds. | Blocks known printing, homing, filament changes, and active software updates. Klipper connectivity/readiness and unapplied hardware drafts are not required. Saves pending settings without restarting when Klipper is available, then calls `/sbin/reboot` with the current default firmware selection. |
| `system.shutdown` | `confirm: true`, optional `action: poweroff` or `halt` | Requests a full system shutdown and returns `accepted: true` when the command succeeds. Defaults to `poweroff`. | Uses the same printer, calibration-save, and software-update safeguards as `system.reboot`, then calls `/sbin/poweroff` or `/sbin/halt` without forcing shutdown. |
| `hardware.get` | `id` | Returns `enabled` for `cartographer`, `dxc2`, or `micro-swiss-flowtech`. Cartographer also returns `x_offset`, `y_offset`, `mesh_min`, `mesh_max`, `mesh_direction`, and `mesh_max_corner_radius`. | Reads the active managed Klipper configuration on verified UDISK. |
| `hardware.patch` | `id`, `key`, `value`, `confirm: true`, optional `transaction` | Stages one `enabled` value or one Cartographer offset or mesh bound. Returns a `transaction` token to pass with later patches and the restart. | Keeps changes in memory for five minutes. Requires an idle managed printer. Does not write files or restart Klipper. |
| `hardware.discard` | `transaction` | Discards a pending hardware draft. | Leaves the files unchanged. |
| `hardware.set` | `id`, `enabled` (boolean), `confirm: true` | Returns `enabled`. A change requires an idle printer and a verified Klipper restart. | Updates the managed Klipper include on verified UDISK. Uses Moonraker to check printer state and verify the restart. Attempts to restore the previous configuration if verification fails. |
| `web.get` | None | Returns `id`, either `fluidd` or `mainsail`. | Reads and verifies the runtime link at `/run/k2-unlocked/web/current`. |
| `web.set` | `id` (`fluidd` or `mainsail`) | Applies the installed client and returns its `id`. | Validates the installed web root and updates the persistent UDISK link `system/platform/web-current` and the runtime link. The saved selection is used at boot. |
| `service.get` | `id` | Returns `running` and `enabled` for a build-approved OpenRC service. | Reads OpenRC's started state and default runlevel on request. |
| `service.set` | `id`, `action`, optional `transaction` | Applies `start`, `stop`, `restart`, `enable`, or `disable` and returns the resulting `running` and `enabled` state. For a staged hardware change, use `id: k2-klipper`, `action: restart`, and its transaction token. | A staged restart checks for concurrent config edits, writes the managed files, and asks OpenRC to restart Klipper once. A failed restart restores the original files. OpenRC manages runtime state and default runlevel membership. |
| `print_watch.get` | Arguments passed to Print Watch, currently `feature` | Returns the agent's feature state unchanged. | Relays to Print Watch through Moonraker. |
| `print_watch.set` | Arguments passed to Print Watch, currently `feature` and `enabled` | Returns the agent's result unchanged. | Relays to Print Watch through Moonraker; does not change the OpenRC service. |
| `ethernet.status` | None | Returns carrier `link` and interface `addresses`. | Reads live interface state. Carrier and an assigned address are separate. |
| `wifi.status` | None | Returns `state`, `ssid`, `addresses`, and `rssi` when available. | Reads live supplicant and interface state. |
| `wifi.scan` | None | Returns a bounded `networks` list with `ssid`, `bssid`, `frequency`, `signal`, and `flags`. | Requests a scan through the supplicant. |
| `wifi.connect` | `ssid` (1–32 bytes), optional `password` | Returns `connected: true`, `address` (IPv4 address or empty), and `dhcp` (`pending`, `unavailable`, or `address_available`). Use an empty password for an open network, a printable ASCII passphrase of 8–63 characters, or a 64-digit hexadecimal PSK. | Uses the supplicant and saves the profile on verified UDISK after association. Attempts to restore the previous network and profile on failure. |
| `internet.check` | None | Returns `reachable`. | Runs a bounded HTTPS probe on demand. |
| `timezone.get` | None | Returns `zone`. | Reads `/etc/timezone` on request. |
| `timezone.set` | `zone` (installed IANA time zone) | Applies the zone and returns `zone`. | Validates against `/usr/share/zoneinfo`, then updates `/etc/timezone` and the `/etc/localtime` link. |
| `usb.get` | None | Returns `drive` with `id`, `device`, `bytes`, and `mounted`, or `drive: null`. | Discovers live removable storage and mount state. |
| `usb.mount` | `id` | Mounts the verified FAT/exFAT volume and returns `mounted: true`. | Uses the same serialized mount path as automatic startup and block-device event handling. |
| `usb.eject` | `id` | Unmounts the verified drive and returns `ejected: true`. | Rechecks the selected drive and mount, and refuses unmanaged or busy mounts. |
| `usb.format` | `id`, `confirm: true` | Formats a verified 256 MB to 2 TB drive as FAT32 and returns `formatted: true` after remounting. | Rechecks the selected drive, unmounts it, and verifies the device before formatting, then mounts the new filesystem. A `mount_failed` error means formatting completed but remounting did not. |
| `usb.export` | `id`, `kind` (`logs` or `timelapse`), `name` | Copies one file and returns the exported `name` and byte count in `bytes`. | Reads the file from Moonraker and checks that the verified USB destination stays mounted. |
| `usb.logs` | `id` | Collects all firmware logs into one ZIP and returns its `name` and `bytes`. | Verifies the mounted USB drive before running `/usr/bin/k2-logs`. Streams directly to a unique USB `.part` file, syncs and renames on success, and removes incomplete output on failure. No archive or scratch files are created on printer storage. Allows up to ten minutes. Requires firmware containing `k2-logs`. |
| `sleep.get` | None | Returns `seconds`, defaulting to 600 when no setting is stored. | Reads the managed setting on verified UDISK. |
| `sleep.set` | `seconds` (integer from 0 to 86400) | Stores and returns `seconds`. Zero disables automatic sleep. | Persists the setting on verified UDISK. The touchscreen tracks activity and controls when to dim or wake the display. |
| `sound.get` | None | Returns `enabled`, defaulting to true. | Reads the persisted audible-feedback preference on verified UDISK. |
| `sound.set` | `enabled` (boolean) | Stores and returns `enabled`. | Enables or disables audible feedback. |
| `sound.play` | `cue` (`rfid_success`) | Returns `queued`: whether the request was accepted, not whether hardware played a sound. | Plays a fixed short cue asynchronously if enabled and a supported beeper is present. Drops requests during playback. |
| `backlight.set` | Exactly one of `percent` (integer from 0 to 100) or `on` (boolean) | Applies the requested brightness or power state and returns `applied: true`. | Writes the printer's sysfs backlight interface. The daemon remembers the last nonzero brightness in memory and uses maximum brightness on wake if it has no saved value. |

The first successful factory identity lookup caches the model, serial, and
hostname together. A failed lookup leaves the cache empty so the next request
can retry. The fallback hostname is read as needed.

## Error messages

K2 System owns the text in `error.message`. Clients can display it directly;
use `error.code` only to decide behavior, such as handling an unavailable
hardware option. Messages explain what happened and what to do next without
including backend output, credentials, or private paths. Clients provide their
own connection message only when the service cannot return a valid response.

After `usb.format`, a `mount_failed` response means the drive was formatted
but could not be mounted. Reconnect the drive rather than formatting it again.
On success, read `usb.get` for the resulting mount state.

## Backend connections

Wi-Fi methods connect to the wpa_supplicant Unix datagram socket at
`/run/wpa_supplicant/wlan0` by default. Use `-wpa-socket` if the image
configures a different path. Hardware changes and USB export use the
Moonraker HTTP API at `http://127.0.0.1:7125` by default. Use
`-moonraker` to override it. These backends are required when the
corresponding methods run.

Set `approved_services` and `moonraker_services` in the OpenRC config to
their respective comma-separated service IDs. Run `k2-system -help` for path, interface, backend, and probe
overrides. The wpa_supplicant configuration needs a control socket and
`update_config=1` for saved Wi-Fi connections. Use a persistent network
profile to load the saved configuration on the next boot. USB formatting needs
`mkfs.fat`.


## USB mount lifecycle

The daemon scans eligible USB storage at startup and subscribes to kernel
block-device events. It debounces bursts of partition events and shares the
platform change lock with formatting, ejection, and other changes. It does not
poll the filesystem continuously. A busy change is retried after it releases
that lock; an unavailable event source is logged and explicit `usb.mount`
remains available.

Only live removable USB SCSI disks are eligible. The service verifies the
sysfs and block-node device numbers, probes held descriptors with `blkid`,
and mounts only FAT or exFAT. It accepts a whole-disk filesystem or exactly
one supported partition; ambiguous disks or volumes are refused. Unknown
filesystems are left untouched and never formatted automatically.

The mount target must be an owned, non-writable-by-others directory with no
symlink components, local files, or unrelated mount. The fixed mount options
are `nodev,nosuid,noexec`, root ownership, and application-readable file and
directory masks. Printer storage cannot be substituted by this mount.

Successful ejection suppresses automatic remounting until removal or an explicit
`usb.mount`. On device removal, the daemon retires only its tracked mount and
refuses to unmount storage used by printer media/log paths. Formatting remains
an explicitly confirmed operation, and the newly formatted drive is remounted
before a successful response. This flow requires the image's `dosfstools`,
`blkid`, mount utilities, and FAT/exFAT kernel support.

Host tests do not qualify physical USB hotplug, storage transfers, or formatting.
Use a disposable drive for the on-printer acceptance checks.

## Package updates

K2 System owns package discovery and installation. Only the general system
socket exposes these methods. The client never supplies repository URLs,
package names, service names or shell commands.

| Method | Parameters | Response |
| --- | --- | --- |
| `packages.status` | None | Current plan, automatic setting, active job and last result |
| `packages.check` | None | Refresh the signed feed and return APK's complete upgrade plan |
| `packages.start` | `package_id` from the reviewed plan | Accepted job with `package_updating` set |
| `packages.automatic` | Boolean `enabled` | Save the preference and return the current state |

Each item in `packages.check` and `packages.status` can include a `notes`
string. Display it as plain text with links and markup disabled. A check
with proposed changes looks for `release-notes.json` beside the verified
`Packages.adb` in the installed K2 feed. The optional document looks like this.

```json
{
  "index_sha256": "<lowercase SHA-256 of Packages.adb>",
  "packages": [
    {"name": "k2-system", "version": "2-r0", "notes": "Fixed startup after an update."}
  ]
}
```

When multiple APKs share a source repository and tag, the document also
supports a `releases` array. Each entry has `repository`, `tag`, one plain
text `notes` field (up to 8 KiB), and a `packages` list of name/version
pairs. The response includes only members in the proposed update. The
top-level package list remains the complete install plan.

The digest ties the text to this index revision. The notes themselves are
unsigned. K2 System only returns exact package name and target version
matches in the proposed transaction. Notes never affect the transaction ID,
solver checks or installation. Status reuses the saved text. The optional
download has a two-second timeout and a 256 KiB limit. Missing, invalid or
stale notes are ignored. Each individual package note can contain up to 1 KiB of UTF-8 text.
The service omits notes that would exceed the control socket response budget.

After a start request, read `packages.status` even if the connection closed
before the reply. Never replay a start on a timeout. The job ID identifies
the same transaction across service restarts. Wait for `package_updating`
to clear and read `package_result`. An empty plan means there is nothing
to install. A check replaces the previous plan and result.

The daemon checks 30 seconds after startup, then every 24 hours following
a successful check. It retries an unavailable feed or a busy printer every
five minutes. Automatic installation defaults to off. It uses the same
worker as a manual update and never installs a full firmware image.

Package updates do not require Klipper to be connected, ready, or reporting
ready motors. When status is available, K2 System rejects known printing,
paused prints, print errors, homing, motion, and filament changes with a specific
message. An unavailable status source does not block a package repair update.
The worker repeats this check directly with Klipper after closing Moonraker to
prevent new print submissions. Full firmware upgrades retain their readiness,
filament, and heater checks.

Pending calibration/configuration changes are saved with `SAVE_CONFIG RESTART=0`
when Klipper is ready and no activity is known. Save failures stop the update
with instructions in the touchscreen's existing popup. A confirmed save is
checked again when status remains available; known pending changes still stop
installation. Saving does not restart Klipper; installation may restart services.

Manual and automatic updates select every `k2-*` package in the signed feed
for the installed platform, including newly published packages. APK resolves
the group in one transaction. A package outside that namespace can change
only if it is a named dependency of a K2 package, directly or transitively,
and its version matches the signed feed. Other Alpine repositories are
disabled. An empty K2 selection skips installation.

The installed repository file selects the K2 feed. APK verifies the index
and packages with the K2 signing key. The worker stages the reviewed files
on verified UDISK and solves the transaction again offline. Unattended package
updates additionally require fresh idle status with no print, filament
attendance or recovery owner, and defer when firmware confirmation is pending.
Manual package repair remains available if printer control services are down. It checks space
for the uncompressed packages and leaves 16 MiB of headroom. Before committing
it pauses Moonraker and checks Klipper directly for a print or motion.
APK triggers restart affected services. The worker starts Moonraker again
and checks installed versions, running services, K2 System and Klipper.

The worker runs in its own session with an inherited lock. It continues if
OpenRC replaces K2 System or the touchscreen. State lives under
`/run/k2-unlocked/packages` for this boot. An abandoned job is reported as
interrupted. The automatic setting lives in `/etc/k2-unlocked/automatic-packages`.
Fresh assembled firmware enables automatic package updates. Package updates
do not replace the setting; full firmware upgrades restore the preceding
setting. An absent setting in an older installation retains its historical
off behavior. Firmware upgrades still require explicit user confirmation.
A power loss can interrupt APK writes. This version does not restore a prior
filesystem or configuration snapshot. Verify recovery and real OpenRC restart
behavior on a test printer before deployment.

## Firmware discovery and download

The same K2 System APK can deliver firmware discovery to printers on an
older compatible feed. The RAM installer belongs to the target release.
Only an explicit `firmware.install` starts the handoff. The automatic
package setting never starts a firmware installation.

| Method | Parameters | Result |
| --- | --- | --- |
| `firmware.channel.get` | None | `installed_channel`, `preferred_channel`; works offline |
| `firmware.channel.set` | `channel`: `stable`, `beta` or `alpha` | Stores the preference and returns both channels; unavailable during an active update or pending trial |
| `firmware.check` | None | `release` with ID, version, Platform and kernel, or null; both channels |
| `firmware.stage` | `release_id` from the check | Acknowledges the download after verifying the offer, idle printer and UDISK |
| `firmware.install` | Reviewed `release_id` and `confirmed: true` | Download or reuse matching verified files, then boot the RAM installer |
| `firmware.status` | None | Release ID and stage (empty, downloading, staged, preparing, restarting, confirming, complete or failed); both channels when storage and feed are available; installation attempts can also include attempt ID, target/installed version and fixed outcome reason |

The offer ID binds the signed release metadata except its descriptive notes.
Editing only release notes does not invalidate an already reviewed upgrade;
changed versions, artifact digests or other signed fields still require a
new confirmation. Each metadata document must pass signature verification.
A previously staged copy with the same offer ID retains its original signed
metadata and signature.

Before the explicit installation handoff, K2 System records the exact signed
metadata identity and attempt ID on verified UDISK platform state. A
download-only stage has no installation receipt. If the printer restarts
without reaching the RAM installer's pending trial, the status reports
an interrupted attempt rather than the ordinary staged download.

Confirmation checks the signed target version, Platform, kernel and
Alpine (when specified), as well as the existing trial assembly and boot
receipt. The durable outcome survives staged-file cleanup. An older
source or target without receipt support cannot provide the same
post-restart confirmation evidence; it retains the existing boot and
cleanup behavior. Failure feedback does not clear pending recovery files
or change boot selection.

The default stable metadata URL is
`https://k2unlocked.org/firmware/latest.json`. Testing metadata is served
at `https://dev.k2unlocked.org/firmware/<channel>/latest.json`.

The service reads distribution endpoint settings from
`/etc/conf.d/k2-system`. Existing installations without these entries
use the same defaults.

| Setting | Default |
| --- | --- |
| `apk_stable_base_url` | `https://k2unlocked.org/apk` |
| `apk_alpha_base_url` | `https://dev.k2unlocked.org/alpha` |
| `apk_beta_base_url` | `https://dev.k2unlocked.org/beta` |
| `firmware_stable_url` | `https://k2unlocked.org/firmware/latest.json` |
| `firmware_alpha_url` | `https://dev.k2unlocked.org/firmware/alpha/latest.json` |
| `firmware_beta_url` | `https://dev.k2unlocked.org/firmware/beta/latest.json` |

The APK URL retains the installed channel and Platform version from
`/etc/apk/k2-unlocked.repositories`, including legacy major-only paths.
Changing the firmware preference does not change the APK channel or rewrite
the repository file. Endpoints must use HTTPS, without credentials,
queries or fragments. Each metadata URL must end in `latest.json`.
Settings take effect on service restart. Full firmware upgrades use the
new image's configuration and preserve the separate channel preference.

Sign the exact JSON bytes with RSA PKCS#1 v1.5 and SHA-256 using the key
corresponding to the installed K2 APK public key. Serve the binary signature
at the same URL with `.sig` appended.

The installed channel is determined by the image's existing APK feed. The
preferred channel controls which signed firmware releases K2 System checks.
Without a saved preference, it follows the installed channel.

| Preferred channel | Eligible firmware releases |
| --- | --- |
| Stable | Stable |
| Beta | Beta and stable |
| Alpha | Alpha, beta and stable |

K2 System offers the highest eligible semantic version strictly newer than
the installed firmware. For the same major, minor and patch, stable outranks
beta and beta outranks alpha. Choosing a less experimental channel never
downgrades the printer. The preference is stored on verified UDISK at
`.k2-unlocked/system/platform/firmware-channel` and survives a full firmware
upgrade; it does not change the installed feed or start an update.

An absent `latest.json` (HTTP 404) on an optional channel means that channel
has no published release. Signature or transport errors fail the check rather
than silently choosing a lower release. A legacy installation without an
explicit firmware version requires its own channel's signed assembly metadata
to establish its identity, even if that channel is excluded by its preference.

Use unprefixed `version`, `platform` and full `kernel` strings. Include
`firmware_sha256` for the existing `k2-unlocked-v<version>.zip` and
`installer_sha256` for `updater.cpio.gz` on the same GitHub release
tagged `v<version>`. The verified updater is staged as `installer.cpio.gz`
for the Platform handoff. Use lowercase hex. For printers without
`/etc/k2-unlocked/firmware-version`, the optional `assemblies` object
maps existing assembly-inputs.sha256 values to installed release versions.
Unknown builds cannot stage an update.

For stable-to-stable upgrades, a newer release warrants a full firmware upgrade
when the exact Platform version, kernel release, or Alpine Linux version changes. The
stable APK feed remains scoped to the Platform major version. Testing
channels publish a new firmware version only for a full image, so a newer
eligible testing or cross-channel release can be offered even when those base versions match.

Publish the target image's `/etc/alpine-release` as the signed `alpine` string
(for example, `3.25.1`). K2 System compares it with the same file on the
printer. If older metadata omits `alpine`, stable compares only Platform
and kernel.

The offer ID binds the entire signed document. Staging and installation
recheck the highest eligible signed release; a superseded ID is rejected.
The worker rechecks all eligible candidate channels after a download and before
the RAM installer handoff. Neither checking nor staging changes
the installed feed. Staging holds the APK lock, checks both downloads,
and publishes the files together under
`/mnt/UDISK/.k2-firmware-update`. The download limits are 384 MiB for the ZIP
and 64 MiB for the installer, with 32 MiB of additional free space required.
A preference change or a newly selected higher release may invalidate an ordinary
verified download. K2 System never removes a pending trial, a recovery backup,
or unrecognized staging contents.

Before accepting `firmware.install`, K2 System checks the printhead switch
and requires an idle filament path. If the API returns `filament_loaded`,
unload the filament and retry. For `filament_unknown`, wait for a valid
sensor reading. A running CFS operation returns `printer_busy` even if the
switch has already cleared. The worker repeats these checks directly with
Klipper before loading the kernel and before stopping Klipper. These
checks do not require a connected CFS or affect APK updates.

A confirmed installation rechecks the matching installer in RAM, verifies the ZIP and
loads the new kernel. The printer must be idle with all heater targets and
power at zero. The worker stops Moonraker and checks Klipper again before
stopping printer services. Failed handoffs attempt to restart those services.

After a trial boot, K2 System checks the slot, assembly identity, running
kernel, boot cleanup, Klipper, Moonraker and touchscreen. It restores the
previous default boot slot and the automatic package update preference.
Confirmation does not require a copy of the previous writable layer.
K2 System renames the stage to `.k2-firmware-update.retired` before deleting
files so a restart can finish cleanup without the release metadata.

A full installation replaces the slot's writable layer. If an older RAM
installer already staged `previous-writable.ext4`, K2 System preserves it at
`/mnt/UDISK/.k2-previous-<release-id>.ext4`. It leaves existing backups alone.
If both copies exist, cleanup stops and keeps the staged files.

Failed checks leave the staging folder for recovery. A power loss
during download can leave a partial folder. After a failed write, use the
Creality fallback.

### Timelapse

The general and Moonraker service sockets accept `timelapse.get` without
parameters and `timelapse.set` with exactly one boolean, `enabled` for recording
or `add_opening` for the intro. Both return the marker state as `enabled` and
the opening preference as `add_opening` when the config is readable and the
option is valid. The switches work independently during a print. See
[the recorder lifecycle](k2-timelapse.md).

Moonraker exposes the same preference through GET and POST
`/machine/timelapse/state`. Its OpenRC provider also forwards GET and POST
`/machine/print_watch/state` to the Print Watch local socket through K2 System.
Print Watch accepts `bed_debris`, `failed_print`, and `no_extrusion` as the
`feature` parameter. A POST includes a boolean `enabled` parameter.

## Boot firmware

On the general socket, `boot.get` returns the saved default in `id` and the
current system in `running`. Both use `unlocked` or `creality`. Send `boot.set`
with an `id` to change the default for subsequent boots. The service checks
printer readiness and serializes changes. The root filesystem helper
`/usr/bin/k2-switch` verifies both slots and reads back the saved selection.
Neither method reboots. Saving the next boot choice does not depend on printer activity,
Klipper readiness, pending calibration, or unapplied hardware drafts. Conflicting
system changes and software updates remain excluded, and the platform helper
validates the installed pair, boot state, and saved selection. If the reply is lost,
call `boot.get` before retrying.
