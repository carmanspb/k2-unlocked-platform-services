# k2-network

[Owner guide to connecting over SSH](https://k2unlocked.org/ssh.html).

Sets the kernel hostname, preserves the stock Ethernet identity, and stages
network settings before Alpine configures its interfaces.

## Lifecycle

OpenRC orders this job after `k2-system` without a hard runtime dependency.
Restarting the system API does not restart this job or Alpine networking.
An installed Wi-Fi profile or a persistent network profile requires
`k2-data-layout` and live verification of UDISK. The job connects to
`/run/k2-unlocked/system.sock` and calls `factory.hostname` before it publishes `/run/k2-unlocked/interfaces`. Alpine's
networking service consumes this file with
`cfgfile=/run/k2-unlocked/interfaces` in `/etc/conf.d/networking`. Firmware assembly uses startup ordering there rather than `rc_need`, and
runs the Platform network-readiness guard before configuring interfaces. Both
preparation and networking are enabled at boot. Older firmware that still sets
`rc_need=k2-network` retains that runtime restart dependency until its startup
configuration is updated. Link, DHCP, and internet availability are independent
of this job's result.

## Ethernet identity

If the built-in Allwinner Ethernet interface has a randomly assigned MAC,
the job reads the first 16 bytes of the existing D1 SID NVMEM provider and
derives the legacy stock Ethernet address. It applies that address before
Alpine starts networking and DHCP. The same hardware ID produces the same
MAC on every boot; no persistent MAC setting or kernel patch is needed.

A permanent or manually assigned address is preserved. An active interface
is never changed, and a device without the built-in Ethernet interface is
skipped. If SID access or MAC assignment fails, the job logs the failure and
continues normal network preparation with the driver's address. Wi-Fi and
the Wi-Fi-only RAM maintenance path are unchanged.

## Repeated preparation

On cold startup, the job loads and qualifies the installed radio bundle.
If `brcmfmac` is already loaded, it verifies the existing interface, country
policy, firmware capabilities, and radio-country readback without unloading
the driver, changing the MAC address, or disconnecting an active link.
Developer trial radio preparation remains cold-start only.

Network profiles are prepared in a private temporary directory before replacing
the runtime files. If Wi-Fi preparation fails and a runtime interface profile
already exists, the job reports failure and preserves that profile and its
credentials. On first startup, when no runtime profile exists, it can still
publish the initial base profile so Ethernet remains available. Temporary
preparation files are removed on success or failure.

## SSH startup

The assembled trial image installs `k2-ssh-prepare` as a separate OpenRC job.
It uses the same `k2-network` executable with `-ssh-only` and requires
`k2-data-layout`. OpenRC orders it after Alpine networking and before Dropbear.
Alpine networking depends on `k2-network`, and Dropbear depends on
`k2-ssh-prepare`. If credential preparation fails, Dropbear stays down and
Alpine can still bring up the configured interfaces.

The job generates an Ed25519 host key and seeds the root password hash from
`/etc/k2-unlocked/root-password.sha512` when the respective saved credential
is missing. It stores both in `system/platform/private` under the managed
UDISK tree. On each SSH-enabled boot, it validates and reuses the saved
credentials, publishes the key at
`/run/k2-unlocked/ssh/dropbear_ed25519_host_key`, and bind mounts a private
runtime shadow file over `/etc/shadow`.

## RAM updater

Run `/usr/sbin/k2-network -maintenance` alone after mounting UDISK. The
helper verifies the mount and reads the saved Ed25519 host key, root
password hash, installed Wi-Fi radio bundle and saved supplicant profile.
It leaves UDISK unchanged and needs neither OpenRC nor the K2 System API.
Missing credentials, radio files or Wi-Fi settings cause a nonzero exit.
Only normal boot can create missing credentials.

The helper prepares the radio, writes the loopback and Wi-Fi interfaces
and `wpa_supplicant.conf` under `/run/k2-unlocked`, stages the host key
under `/run/k2-unlocked/ssh` and mounts the runtime shadow file read-only
over `/etc/shadow`. The RAM updater starts Wi-Fi, DHCP and Dropbear only
after the helper succeeds. A successful exit does not guarantee a connection.

## Profile and command line

Set `persistent_profile=true` in `/etc/conf.d/k2-network` to read
`interfaces` from `system/platform/network` on verified UDISK.
The default profile comes from `/etc/k2-unlocked/network/interfaces`.
If the source directory contains `wpa_supplicant.conf`, the job also
publishes it with mode `0600` under `/run/k2-unlocked`.
The `k2-network` OpenRC job also supports combined preparation through
`ssh_enabled=true`. This makes credential setup part of the network job's
result. Developer Boot uses this setting. The assembled trial image uses
the separate job described above.

Normal network preparation requires the system API socket. Start `k2-system` before
manually starting `k2-network` if the API is stopped. SSH-only preparation
uses verified UDISK directly. Run `k2-network -help` for path overrides.

## Broadcom SDIO radios

Full firmware and the RAM updater select the firmware and calibration pair
using the WLAN function on the SDIO bus. AP6256 uses `02D0:A9BF` and
`brcmfmac43456-sdio`. The AP6212A candidate uses `02D0:A9A6` and
`brcmfmac43430-sdio`. The installer imports the files from the printer.
The service requires exactly one matching WLAN function and both files
before loading `brcmfmac`. AP6212A still needs physical verification.

## Experimental AIC SDIO radios

The installed radio directory can carry an `aic-device` marker with `C08D`
(AIC8800DC) or `0082` (AIC8800D80). The installer copies the corresponding
stock firmware and board files from the printer. The service checks the
SDIO card against the marker before requesting `aic8800_fdrv`. Its module
dependencies load the BSP and cfg80211. Startup verifies the driver binding,
MAC address and regulatory domain. A repeat invocation verifies the active
link without changing it. Bundles without the marker retain the Broadcom
flow. Developer Boot still uses the original Broadcom profile.

Use a kernel module package built with the matching external SDIO drivers.
Both AIC variants need verification on a printer before release.
