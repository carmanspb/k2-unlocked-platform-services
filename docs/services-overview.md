# K2 firmware services overview

[System services overview for printer owners](https://k2unlocked.org/features/platform-services/index.html).

This document defines the intended service layout for assembled K2 firmware
and Developer Boot. Firmware assembly selects the services for each build.
Platform supplies the Linux base. Firmware assembly adds the K2 boot splash
and boot cleanup services.

## Service selection and startup

| Stage | K2 service | Depends on | Responsibility | Run policy | Base Linux | Developer Boot | Platform | Assembled Firmware |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 0 | [k2-bootsplash](k2-bootsplash.md) | Display device available | Play the startup animation and release the display when the selected boot mode is ready. | Starts every boot and exits after handoff or final status | — | Yes | — | Yes |
| 1 | [k2-system](k2-system.md) | Runtime socket directory | Serve local requests and manage verified USB mounts at startup and on block-device events. Stay running. | Starts every boot and stays running | — | Yes | — | Yes |
| 1 | [k2-data-layout](k2-data-layout.md) | UDISK mounted by Alpine | Verify the mount, then create or repair managed directories, permissions, and links. Finish after preparing the layout. | One-shot on every boot | — | Paths required for inspection | — | Paths required by the selected firmware services |
| 1 | [k2-boot-cleanup](k2-boot-cleanup.md) | Alpine `localmount` | Restore temporary boot settings for a verified consumed K2 Unlocked one-time boot request. | One-shot on every boot when enabled | — | — | — | Yes |
| 2 | [k2-network](k2-network.md) | `k2-system` for the derived hostname. Wait for verified UDISK when the selected network settings require it. | Set the hostname and prepare the network profile. Finish before Alpine starts its interfaces. | One-shot on every boot | — | Yes | — | Yes |
| 2 | [k2-application-settings](k2-application-settings.md) | `k2-system` for model selection, `k2-data-layout` for verified storage, and bundled defaults | Seed missing settings, or back up and replace mapped settings after a Config APK version change. | One-shot on every boot and during config upgrades | — | — | — | Yes |
| 3 | [k2-dev-wifi](k2-dev-wifi.md) | `k2-data-layout` for verified UDISK and `k2-network` for baseline interface settings | Prepare the staged Wi-Fi profile and radio before Alpine networking starts. Keep the baseline settings when no profile was staged. | One-shot on every boot | — | Yes | — | — |
| 4 | [k2-ssh-prepare](k2-network.md#ssh-startup) | `k2-data-layout`. Ordered after Alpine networking and before Dropbear. | Prepare persistent Dropbear credentials independently of network startup. | One-shot when started as an SSH dependency | — | — | — | Required by Dropbear in the assembled trial image |
| 4 | [k2-hardware-bus](k2-hardware-bus.md) | Application Settings and factory model selection; starts before Klipper | Start the native peripheral UART owner with its deployed policy and coordinate its lifecycle with Klipper. | Required by Klipper in assembled firmware; stays running | — | — | — | Yes |
| 5 | [k2-print-watch](k2-print-watch.md) | Ordered after Camera and Moonraker; no SSH dependency | Receive bed-rise and print-layer events, request camera snapshots, and manage one inference model at a time. | Enabled at boot and stays running; detection features are controlled separately | — | — | — | Yes |
| 5 | [k2-timelapse](k2-timelapse.md) | Requires Application Settings and starts after Camera and Moonraker | Capture layer starts and long-layer samples within a storage budget, then assemble or retry queued recordings. | Starts at boot with capture off by default | — | — | — | Yes |

Creality Bridge stages LAN and Cloud file transfers in its private UDISK
scratch directory before passing them to Moonraker or Cloud storage. See [the storage layout](k2-data-layout.md#layout-file) for the
default path and configuration setting.

The build columns show which K2 services each build includes or enables.
Base Linux supplies the base filesystem and packaged Linux services. In the table, **Platform** means the base archive used by firmware assembly.
The assembled image inherits the services included in that archive. The run policy applies when a bootable image enables a service.

Stages show which work can start together. Each service waits only for its own
dependencies. In stage 1, the API can open its socket while Alpine mounts
UDISK. In stage 2, application settings wait for the layout to be ready.
Services that consume application settings start after those settings are
provisioned.

Alpine's packaged OpenRC services mount filesystems, configure interfaces,
collect system logs, and synchronize time. Alpine networking waits for `k2-network`, or for `k2-dev-wifi` in
Developer Boot, then brings up the configured Ethernet and Wi-Fi interfaces.
Network preparation finishes even when no cable, DHCP lease,
or internet connection is available.

## k2-bootsplash Service

`k2-bootsplash` is an OpenRC service that runs on every boot as soon as the
display device is available. Firmware assembly adds the service, animation, and OpenRC definition
to Assembled Firmware. Developer Boot uses the same service and animation
with its own mode setting.

1. Play the animated K2 Unlocked splash from
   `/usr/share/k2-unlocked/boot-splash.gif` while startup continues in parallel.
   [Source GIF](https://github.com/carmanspb/k2-unlocked-platform/blob/develop/platform/rootfs/profiles/system/assets/boot-splash.gif)
2. In Assembled Firmware mode, wait for the touchscreen to prepare its
   first frame and request the display through a local socket in `/run`.
   Stop drawing, release the display with the last splash frame visible,
   and acknowledge the request so the touchscreen can present its frame.
   If the request times out, show a startup error and leave it visible.
3. In Developer Boot mode, wait for the required local startup jobs,
   including network and SSH preparation when enabled. Readiness is
   independent of Ethernet link, Wi-Fi association, and DHCP. Show
   **Developer Boot ready** and leave that frame visible.

The service exits after the handoff or after displaying the final status.

## k2-system Service

### API breakdown

| Method | Action | Result or effect |
| --- | --- | --- |
| `factory.model` | Get factory model | Returns `model`, such as `K2Plus`. |
| `factory.serial` | Get factory serial | Returns the 14-character `serial` to authorized local clients. |
| `factory.hostname` | Get hostname | Returns `hostname`, such as `K2Plus-65DF`. |
| `hardware.get` | Get a managed hardware option | Returns `enabled` for `cartographer`, `dxc2`, or `micro-swiss-flowtech`. |
| `hardware.set` | Set a managed hardware option | Applies a managed option with confirmation and an idle check. |
| `web.get` | Get the active web client | Returns `id`, either `fluidd` or `mainsail`. |
| `web.set` | Select a web client | Applies the installed client and returns its `id`. |
| `service.get` | Get service state | Returns `running` and `enabled` for a build-approved OpenRC service. |
| `service.set` | Change service state | Applies `start`, `stop`, `restart`, `enable`, or `disable` and returns the resulting `running` and `enabled` state. |
| `print_watch.get` | Get debris detection state | Returns availability and live enabled state for the touchscreen toggle. |
| `print_watch.set` | Change debris detection state | Relays the toggle to Print Watch without stopping its service. |
| `ethernet.status` | Get Ethernet status | Returns carrier `link` and interface `addresses`. |
| `wifi.status` | Get Wi-Fi status | Returns `state`, `ssid`, `addresses`, and `rssi` when available. |
| `wifi.scan` | Scan for Wi-Fi networks | Returns a bounded `networks` list with `ssid`, `bssid`, `frequency`, `signal`, and `flags`. |
| `wifi.connect` | Connect to Wi-Fi | Associates with the selected network and saves the profile. |
| `internet.check` | Check internet reachability | Returns `reachable`. |
| `timezone.get` | Get the time zone | Returns `zone`. |
| `timezone.set` | Set the time zone | Applies the zone and returns `zone`. |
| `usb.get` | Find removable USB storage | Returns `drive` with `id`, `device`, `bytes`, and `mounted`, or `drive: null`. |
| `usb.eject` | Eject a USB drive | Unmounts the verified drive and returns `ejected: true`. |
| `usb.format` | Format a USB drive | Formats a verified drive as FAT32 after explicit confirmation. |
| `usb.export` | Export a printer file to USB | Copies one file and returns the exported `name` and byte count in `bytes`. |
| `sleep.get` | Get the display sleep timeout | Returns `seconds`, defaulting to 600 when no setting is stored. |
| `sleep.set` | Set the display sleep timeout | Stores the screen-off timeout. Zero disables automatic sleep. |
| `backlight.set` | Set the display backlight | Applies a brightness level or turns the backlight on or off. |

[Full k2-system API reference](k2-system.md#local-api)

### Factory identity and hostname

Creality's `get_sn_mac.sh` gets the `model` and `sn` fields through
`keybox`. The `k2-system` service reads those same factory records directly.
They live on internal eMMC outside both firmware slots and can be read
before UDISK is mounted.

1. Open the internal eMMC block device read-only. On the reviewed K2 Plus
   layout, the factory area starts at 6 MiB on `/dev/mmcblk0`.
2. Read the primary and mirrored factory maps to locate the `model` and
   `sn` records by name. Read only those records and their mirrored copies.
3. Validate each record's name, payload length, and checksum. Use a valid
   copy if the other copy fails validation. If both copies are valid but
   disagree, return an identity error.
4. Map the factory model code to the hostname prefix. The current mapping
   uses `F008` → `K2Plus` and `F012` → `K2Pro`. Validate that the factory
   serial contains exactly 14 hexadecimal characters.
5. Join the model prefix and the last four serial characters with a hyphen.
   For example, model `F008` and a serial ending in `65DF` produce
   `K2Plus-65DF`.

If the lookup fails, **Get hostname** returns the value in `/etc/hostname`.
The model and serial requests return an identity error. A later request can
retry. The API writes neither a hostname file nor a copy of the factory
identity.

The storage layout and model mapping must be verified on each supported
hardware layout before using them to select printer configuration.

## k2-data-layout Service

`k2-data-layout` is a one-shot OpenRC service with no client API or resident
process. It depends on Alpine's UDISK mount. It runs on every boot and
finishes when the selected build's persistent directory layout is ready.

See the [firmware assembly guide's persistent storage layout](https://github.com/carmanspb/k2-unlocked/blob/main/docs/development/firmware-assembly-layout.md#persistent-storage)
for the directory tree and the [folder permissions reference](https://github.com/carmanspb/k2-unlocked/blob/main/docs/development/folder-permissions.md)
for ownership and modes.

1. Verify that `/mnt/UDISK` is the expected writable filesystem. If the
   mount is missing, read-only, or invalid, wait for the configured retry
   interval and check again. Make no changes until verification succeeds.
   If all configured retries fail, report the mount problem and exit with
   a nonzero status so OpenRC marks the service as failed.
2. Check whether `/mnt/UDISK/.k2-unlocked` exists and matches the selected
   build's layout. Check path types, ownership, permissions, and symlink
   targets. If it already matches, return success without making changes.
3. Create missing managed directories and links. Repair incorrect
   ownership, permissions, and symlink targets. If a file or directory
   blocks a managed path, preserve it before recreating the expected path.
   Before rebuilding an existing config directory, verify an archive of
   the live settings in `printer_data/config/`. Preserve any
   existing backups separately.
4. Verify the resulting layout and return success. Keep the contents of
   existing settings, logs, and printer data.

`k2-data-layout` checks and repairs the paths selected for this build. OpenRC
records the job's result. `k2-application-settings` waits for success, and
`k2-system` can then accept requests that use the verified persistent paths. A failure identifies the mount or path that needs attention.

### Configuration archives

`k2-data-layout` checks that `printer_data/config/` and its required
subdirectories exist. Creating missing directories or correcting ownership
and permissions leaves the existing files in place. A fresh config directory
has no backup to create.

If repair requires rebuilding an existing printer config directory, archive
only the contents of `printer_data/config/` and verify the archive
before replacing the directory. Include calibration values stored in those
settings files and exclude any one-time registration keys.

Store archives in `printer_data/config/backups/` so users can download them
from Moonraker. Exclude this directory from new archives and preserve it
when rebuilding the config directory. K2 Application Settings migrates
older archives from the sibling `printer_data/backups/` directory.

### Web selection

The web client selection is separate persistent state at
`/mnt/UDISK/.k2-unlocked/system/platform/web-current`. On first boot, select
Fluidd. Keep a valid existing selection on later boots.
Expose it through `/run/k2-unlocked/web/current` for the web server.
Changing the web client does not create a configuration archive.

## k2-boot-cleanup Service

After Alpine mounts local storage, `k2-boot-cleanup` checks for a consumed
K2 Unlocked one-time boot request. It verifies the installer's record and
bootloader state, restores the temporary boot settings, checks the readback,
and clears the saved request. The default boot slot stays selected.
Networking and the touchscreen can start independently of cleanup.

See [k2-boot-cleanup](k2-boot-cleanup.md) for the boot request handling rules.

## k2-network Service

`k2-network` runs once per boot before Alpine networking. It requests the
hostname from `k2-system`, applies it to the kernel before DHCP, preserves the
stock Ethernet MAC when the driver would otherwise use a random address, and
publishes the selected interface settings under `/run`. It verifies UDISK
when the selected profile or installed Wi-Fi setup needs persistent storage.
Alpine networking then brings up the configured interfaces.

### SSH startup

The assembled trial image installs `k2-ssh-prepare` as a separate OpenRC
job that runs the same `k2-network` executable in `-ssh-only` mode. The
separate job isolates failures. Alpine networking waits for `k2-network`,
and Dropbear waits for `k2-ssh-prepare`. If credential preparation fails,
Dropbear stays down and Alpine can still bring up Ethernet or Wi-Fi.
The Developer Boot image enables SSH preparation inside its
`k2-network` job.

On first use, the job generates a Dropbear host key and seeds the root
password hash from the image when either credential is missing. On later
boots, it validates and reuses the saved credentials. See
[SSH startup in the k2-network reference](k2-network.md#ssh-startup).

## k2-dev-wifi Service

`k2-dev-wifi` is a one-shot for developers using Developer Boot. When
preparing Developer Boot from stock Creality firmware, provisioning can stage
the active Wi-Fi network's SSID and WPA-PSK credential in private storage
on the printer. The image can boot with those credentials without shipping
them or asking the developer to enter the password again.

After `k2-network` prepares the baseline settings, `k2-dev-wifi` loads the
staged radio firmware, verifies the radio's country setting, and publishes
the staged profile under `/run`. Alpine networking uses the profile to
reconnect to the same Wi-Fi. If no profile was staged, the job keeps the
baseline settings. See [k2-dev-wifi](k2-dev-wifi.md) for the staging contract.

## k2-application-settings Service

This one-shot service runs on every boot of assembled firmware after
`k2-data-layout` succeeds. It gets the printer model from `k2-system`
and selects the bundled defaults for that model and the applications
included in the build.

On first startup, the printer settings directory is expected to be empty.
Install the defaults for the detected printer model and the selected
applications. If the model cannot be identified or the required defaults
are unavailable, fail before writing settings.

When the Config APK version is unchanged or absent, copy in missing settings
without comparing existing files to the packaged defaults. When the version
changes, archive and verify the existing printer configurations before
replacing the mapped files. The applied version lives on rootfs; timestamped
archives remain on UDISK. See [application settings](k2-application-settings.md)
for the update and recovery contract.

The service exits after provisioning. Applications that need these
settings wait for it to succeed. Developer Boot leaves this service out.

## k2-print-watch Service

`k2-print-watch` receives bed-rise and print-layer events through Moonraker.
It loads the selected model, requests camera frames, and reports two-frame
detections. Bed-rise inspection takes priority over print monitoring; only
one model is loaded at a time. Debris and failed-print detection have separate
switches. Models are supplied separately from the service package. See
[Print Watch](k2-print-watch.md) for setup and API details.
