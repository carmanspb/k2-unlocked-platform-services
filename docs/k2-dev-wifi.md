# k2-dev-wifi

Prepares a staged wireless profile and verifies the radio before Alpine
networking starts in Developer Boot.

## Lifecycle

The one-shot runs after `k2-data-layout` and `k2-network`. With no staged
profile, it leaves the baseline interfaces file in place and exits
successfully. With a staged profile, it stages the firmware in RAM,
loads the radio, verifies its country setting, and publishes the runtime
supplicant and interfaces files. Alpine networking brings up Wi-Fi later.

## Staging contract

Stage the profile in `.k2-unlocked/system/platform/wifi/staged` on UDISK.
The directory must be root-owned with mode `0700`. Its files must be
root-owned with mode `0600`.

| File | Contents |
| --- | --- |
| `interfaces`, `wpa_supplicant.conf` | Alpine interface settings and the matching supplicant configuration |
| `country`, `expected_mac` | Two-letter radio country or `00`, and the lower-case radio MAC address |
| `brcmfmac43456-sdio.bin`, `brcmfmac43456-sdio.txt` | Driver firmware and board data |
| `radio-country.get`, `radio-country.expected` | Vendor command input and expected binary readback |

The job requires no socket. It reads the staged files directly and
prepares the radio with local commands. It accepts `-mount`, `-device`, and
`-runtime`. For a staged profile, OpenRC needs `modprobe`, `ip`, and
`iw` and an unloaded `brcmfmac` driver. A failed preparation exits
nonzero and leaves the baseline interfaces file available.
