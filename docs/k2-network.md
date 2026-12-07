# k2-network

Sets the kernel hostname and stages network settings before Alpine
configures its interfaces.

## Lifecycle

OpenRC waits for `k2-system`. An installed Wi-Fi profile or a persistent network profile also requires
`k2-data-layout` and live verification of UDISK. The job connects to
`/run/k2-unlocked/system.sock` and calls `factory.hostname` before it publishes `/run/k2-unlocked/interfaces`. Alpine's
networking service consumes this file with
`cfgfile=/run/k2-unlocked/interfaces` in `/etc/conf.d/networking`. Set
`rc_need=k2-network` there, or `rc_need=k2-dev-wifi` for Developer Boot. Link, DHCP, and internet
availability are independent of this job's result.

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

Network preparation requires the system API socket. SSH-only preparation
uses verified UDISK directly. Run `k2-network -help` for path overrides.
