# k2-network

Sets the kernel hostname and stages network settings before Alpine
configures its interfaces. On SSH-enabled images, it also prepares the
printer's Dropbear identity and root password.

## Lifecycle

OpenRC waits for `k2-system`. A persistent profile or SSH also requires
`k2-data-layout` and live verification of UDISK. The job connects to
`/run/k2-unlocked/system.sock` and calls `factory.hostname` before it publishes `/run/k2-unlocked/interfaces`. Alpine's
networking service consumes this file with
`cfgfile=/run/k2-unlocked/interfaces` in `/etc/conf.d/networking`. Set
`rc_need=k2-network` there, or `rc_need=k2-dev-wifi` for Developer Boot. Link, DHCP, and internet
availability are independent of this job's result.

When SSH is enabled, the job reuses the saved Ed25519 host key and
SHA-512 root password hash in `system/platform/private` under the managed
UDISK tree. It initializes missing credentials from a generated key and a
bundled hash. It binds a private runtime shadow file over `/etc/shadow`.
Configure Dropbear to use the prepared key at
`/run/k2-unlocked/ssh/dropbear_ed25519_host_key` and require this job in
its OpenRC dependencies. The firmware's password-change mechanism writes
the persistent `root-password.sha512` file.

## Profile and command line

Set `persistent_profile=true` in `/etc/conf.d/k2-network` to read
`interfaces` from `system/platform/network` on verified UDISK.
The default profile comes from `/etc/k2-unlocked/network/interfaces`.
If the source directory contains `wpa_supplicant.conf`, the job also
publishes it with mode `0600` under `/run/k2-unlocked`.
Set `ssh_enabled=true` to turn on SSH preparation. The image supplies
the initial hash at `/etc/k2-unlocked/root-password.sha512`.

The system API socket is required on every run. The job listens on no socket. Run `k2-network -help` for path overrides.
It exits nonzero when a required input or credential fails validation.
