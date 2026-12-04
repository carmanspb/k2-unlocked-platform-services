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

Send one newline-terminated JSON object with `version`, `method`, and
optional `params`. The server sends one line with `result` or
`error.code` and `error.message`, then closes the connection.

```json
{"version":1,"method":"factory.hostname"}
```

```json
{"result":{"hostname":"K2Plus-65DF"}}
```

Requests are capped at 16 KiB and responses at 64 KiB. The daemon accepts
up to eight simultaneous connections with bounded read, operation, and
write times. State changes are serialized and concurrent changes can
receive `busy`. It writes no request logs. Boot errors go to OpenRC.

| Method | Parameters | Result or effect |
| --- | --- | --- |
| `factory.model`, `factory.serial`, `factory.hostname` | None | Returns the named field. Hostname falls back to `/etc/hostname`. |
| `hardware.get` | `id` | Returns `enabled` for `cartographer`, `dxc2`, or `micro-swiss-flowtech`. |
| `hardware.set` | `id`, `enabled`, `confirm: true` | Checks idle state through Moonraker, updates the managed Klipper include, then restarts and verifies Klipper. Restores the prior config if verification fails. |
| `web.get`, `web.set` | Set takes `id` | Returns or selects `fluidd` or `mainsail`. Selection updates the persistent and runtime links. |
| `service.get`, `service.set` | `id`, plus `action` | Returns `running` and `enabled` for a build-approved OpenRC service. Actions are `start`, `stop`, `restart`, `enable`, and `disable`. |
| `ethernet.status` | None | Returns carrier `link` and interface `addresses` as separate fields. |
| `wifi.status`, `wifi.scan` | None | Returns supplicant state and addresses, or a bounded list of scan results. |
| `wifi.connect` | `ssid`, `password` | Associates through wpa_supplicant and saves the profile. Supply an empty password for an open network. The previous network is restored on failure. |
| `internet.check` | None | Returns `reachable` based on a bounded HTTPS probe. |
| `timezone.get`, `timezone.set` | Set takes `zone` | Returns or applies an installed IANA time zone. |
| `usb.get` | None | Returns `drive` with its opaque `id`, device, size in bytes, and mount status, or `null`. |
| `usb.eject`, `usb.format` | `id`, plus `confirm: true` | Unmounts the verified drive or formats it as FAT32. Unmanaged or busy mounts are refused. |
| `usb.export` | `id`, `kind`, `name` | Copies one Moonraker file to a verified mounted drive. Use `logs` or `timelapse` for `kind`. Returns the exported name and byte count. |
| `sleep.get`, `sleep.set` | Set takes `seconds` | Returns or stores the display timeout. Zero disables automatic sleep. |
| `backlight.set` | `percent` or `on` | Sets brightness from 0 to 100 percent or switches the backlight on or off. |

## Backend connections

Wi-Fi methods connect to the wpa_supplicant Unix datagram socket at
`/run/wpa_supplicant/wlan0` by default. Use `-wpa-socket` if the image
configures a different path. Hardware changes and USB export use the
Moonraker HTTP API at `http://127.0.0.1:7125` by default. Use
`-moonraker` to override it. These backends are required when the
corresponding methods run.

Set `approved_services` in the OpenRC config to the build's comma-separated
service IDs. Run `k2-system -help` for path, interface, backend, and probe
overrides. The wpa_supplicant configuration needs a control socket and
`update_config=1` for saved Wi-Fi connections. Use a persistent network
profile to load the saved configuration on the next boot. USB formatting needs
`mkfs.fat`.
