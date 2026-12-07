# K2 firmware services overview

This document defines the intended service layout for assembled K2 firmware
and Developer Boot. Firmware assembly selects the services for each build.
Platform supplies the Linux base, its packaged services, and the K2 boot splash
inherited by assembled firmware.

## Service selection and startup

| Stage | K2 service | Depends on | Responsibility | Run policy | Base Linux | Developer Boot | Platform | Assembled Firmware |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 0 | [k2-bootsplash](k2-bootsplash.md) | Display device available | Play the startup animation and release the display when the selected boot mode is ready. | Starts every boot and exits after handoff or final status | — | Yes | Included | Inherited from Platform |
| 1 | [k2-system](k2-system.md) | Runtime socket directory | Serve local requests for identity, status, and supported file operations. Stay running. | Starts every boot and stays running | — | Yes | — | Yes |
| 1 | [k2-data-layout](k2-data-layout.md) | UDISK mounted by Alpine | Verify the mount, then create or repair managed directories, permissions, and links. Finish after preparing the layout. | One-shot on every boot | — | Paths required for inspection | — | Paths required by the selected firmware services |
| 1 | [k2-boot-cleanup](k2-boot-cleanup.md) | Alpine `localmount` | Restore temporary boot settings for a verified consumed K2 Unlocked one-time boot request. | One-shot on every boot when enabled | — | — | Packaged by Platform Services | Enabled by Platform image selection |
| 2 | [k2-network](k2-network.md) | `k2-system` for the derived hostname. Wait for verified persistent storage when the network profile is on UDISK or SSH is enabled. | Set the hostname, prepare the network profile, and prepare SSH when enabled. Finish before Alpine starts its interfaces. | One-shot on every boot | — | Yes | — | Yes |
| 2 | [k2-application-settings](k2-application-settings.md) | `k2-system` for model selection, `k2-data-layout` for verified storage, and bundled defaults | Seed missing settings for the selected applications and printer model. Preserve existing settings, then finish. | One-shot on every boot | — | — | — | For selected applications |
| 3 | [k2-dev-wifi](k2-dev-wifi.md) | `k2-data-layout` for verified UDISK and `k2-network` for baseline interface settings | Prepare the staged Wi-Fi profile and radio before Alpine networking starts. Keep the baseline settings when no profile was staged. | One-shot on every boot | — | Yes | — | — |

The build columns show which K2 services each build includes or enables.
Base Linux supplies the base filesystem and packaged Linux services. In the table, **Platform** means the base archive used by firmware assembly.
The assembled image inherits the services included in that archive. The run policy applies when a bootable image enables a service.

Stages show which work can start together. Each service waits only for its own
dependencies. In stage 1, the API can open its socket while Alpine mounts
UDISK. In stage 2, application settings wait for the layout to be ready.
Services that consume application settings start after those settings are
provisioned.

Alpine's packaged OpenRC services mount filesystems, configure interfaces,
collect system logs, and synchronize time. Alpine networking waits for
`k2-network`, then brings up the configured Ethernet and Wi-Fi interfaces.
Network preparation finishes even when no cable, DHCP lease,
or internet connection is available.

## k2-bootsplash Service

`k2-bootsplash` is an OpenRC service that runs on every boot as soon as the
display device is available. Platform includes the service, animation, and
OpenRC definition in Assembled Firmware mode. Assembled firmware inherits
them from Platform. Developer Boot uses the same service and animation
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

| Request | Returns or does | Source and lifetime |
| --- | --- | --- |
| Get factory model | Printer model, such as K2 Plus. Firmware initialization uses it to select application defaults. | Factory identity, cached for the boot |
| Get factory serial | The printer's factory serial, available to authorized local clients. | Factory identity, cached for the boot |
| Get hostname | Returns the hostname derived from the factory model and the last four serial characters, such as `K2Plus-65DF`. If either factory field cannot be validated, returns the fallback from `/etc/hostname`. | Factory identity, cached for the boot when valid. Fallback from `/etc/hostname`. |
| Read or change a managed hardware option | Report the current option or enable or disable Cartographer, the DXC2 extruder profile, or the Micro Swiss FlowTech profile. Apply the managed configuration change only after confirmation and an idle check. | K2 owns the configuration change. Use Moonraker to verify printer state, request a Klipper restart, and confirm the result. Restore the previous configuration if the change cannot be verified. |
| Get web current | Return the active web client ID, `fluidd` or `mainsail`. | Read the verified runtime web selection. |
| Set web current | Select an installed client by its ID, `fluidd` or `mainsail`. Apply the selection and preserve it across reboots. | After data layout is ready, validate the installed web root, then replace the persistent `system/platform/web-current` link and the runtime `/run/k2-unlocked/web/current` link. Preserve the previous selection if applying the new one fails. |
| Read or change service state | Report whether an approved OpenRC service such as Creality Bridge is running and enabled at boot. Provide separate actions for start, stop, restart, enable at boot, and disable at boot. | Check the services allowed by the build profile. The touchscreen supplies an approved service ID and an action. |
| Get Ethernet status | Report whether the wired link is up and which IP address it has. | Read live interface state. A connected cable and an assigned IP address are separate states. |
| Inspect or configure Wi-Fi | Report connection status and IP address, scan for networks, or connect to a selected network. | Use the networking backend. Keep credentials private and retain the previous profile if the new connection fails. |
| Check internet connectivity | Report whether an Internet connection is reachable when the touchscreen explicitly requests a check. | Run a bounded check on demand. An Ethernet or Wi-Fi connection alone does not establish internet access. |
| Read or set the time zone | Report the current time zone or apply a supported zone. | Use the installed time-zone database and the firmware's managed time settings. |
| Inspect, eject, or format removable USB storage | Report the available removable drive or apply the chosen action to it. Require explicit confirmation before formatting. | Select and verify the removable device in the system API. Refuse operations on printer storage or media in use. |
| Export printer files to USB | Export selected logs or a recording to verified removable storage. | Moonraker supplies printer logs and recordings. K2 owns the local USB destination and checks that it stays mounted during the copy. |
| Read or change display sleep settings | Report or set the screen-off timeout, including disabling automatic sleep. | Store the managed setting. The touchscreen tracks user activity and requests a backlight change when it sleeps or wakes. |
| Set display backlight | Apply a supported brightness level or turn the backlight off or on. | Use the printer's backlight interface. |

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

### Cached values

| Value | Cached form |
| --- | --- |
| Factory model | Validated product name, such as `K2Plus`. |
| Factory serial | Validated 14-character serial, accessible only to authorized local clients. |
| Derived hostname | Model prefix and last four serial characters, such as `K2Plus-65DF`. |

The first successful identity lookup fills all three values together. Keep
them in memory for the life of the API process. A failed lookup leaves the
cache empty, so the next request can retry. Read the hostname fallback from
`/etc/hostname` when needed. Read changing information, such as network
status and available storage, on request.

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
   the live settings in `printer_data/config/printer/`. Preserve any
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
only the contents of `printer_data/config/printer/` and verify the archive
before replacing the directory. Include calibration values stored in those
settings files and exclude any one-time registration keys.

`printer_data/config/backups/` can already contain archives from previous
repairs. Keep those archives as separate files and add the new archive
alongside them. If the parent config directory must be rebuilt, preserve the
previous archives separately and restore them to `backups/` after the rebuild.
Create `backups/` when there is an archive to store.

### Web selection

The web client selection is separate persistent state at
`/mnt/UDISK/.k2-unlocked/system/platform/web-current`. On first boot, select
Fluidd. Keep a valid existing selection on later boots.
Expose it through `/run/k2-unlocked/web/current` for the web server.
Changing the web client does not create a configuration archive.

## k2-network Service

`k2-network` runs once per boot before Alpine's networking service. It
sets the running hostname, prepares network settings, and prepares SSH when
the build enables it.

1. Request the hostname from `k2-system` and apply it to the running
   kernel before DHCP. The API derives it from factory identity and uses
   the default in `/etc/hostname` when the factory identity is unavailable.
2. Prepare the selected interface settings. Wait for the verified UDISK
   mount if the selected network profile is stored there. Keep any
   temporary network inputs in `/run`.
3. When SSH is enabled, wait for verified private storage and prepare the
   credentials described below.
4. Finish once preparation is complete. OpenRC starts Alpine networking
   to bring up the configured Ethernet and Wi-Fi interfaces, then starts
   Dropbear when SSH is enabled and its credentials are ready.

The job exits after preparation. It does not wait for a cable, Wi-Fi
association, a DHCP lease, or internet access.

### SSH startup

`k2-network` prepares SSH credentials before OpenRC starts Dropbear.

| Case | Behavior |
| --- | --- |
| First K2 Unlocked install | Generate a unique Dropbear host key on the printer and store it in private persistent storage. Initialize the root password from the predefined password hash shipped in the image. |
| Later boot or firmware update | Reuse the saved host key and root password hash. Preserve any password the user has changed. Replacing the firmware image does not reset either credential. |

Each credential is initialized only when absent. Existing credentials
must pass validation before use. If private storage is unavailable or a
saved credential is invalid, report the problem before starting Dropbear.

## k2-application-settings Service

This one-shot service runs on every boot of assembled firmware after
`k2-data-layout` succeeds. It gets the printer model from `k2-system`
and selects the bundled defaults for that model and the applications
included in the build.

On first startup, the printer settings directory is expected to be empty.
Install the defaults for the detected printer model and the selected
applications. If the model cannot be identified or the required defaults
are unavailable, fail before writing settings.

On every startup, copy in any missing settings files for the selected
applications. Leave existing files in place without comparing their
contents to the packaged defaults. A user-edited file is treated the same
as any other existing file.

For builds with CFS, the service can also import saved Creality slot
profiles when Klipper's CFS state file is absent. See
[Creality CFS slot profiles](k2-application-settings.md#creality-cfs-slot-profiles).

The service exits after provisioning. Applications that need these
settings wait for it to succeed. Developer Boot leaves this service out.
