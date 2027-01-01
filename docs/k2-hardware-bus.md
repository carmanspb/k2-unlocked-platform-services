# K2 Hardware Bus service

The Hardware Bus service runs the
[native Hardware Bus component](https://github.com/carmanspb/k2-unlocked-hardware-bus)
for K2 Unlocked's assembled printer firmware. Platform Services owns deployment
and service coordination, not the peripheral protocol or Klipper's print
motion and protection logic.

## Package ownership

The package feed versions and installs the following components independently:

| Package | Owner | Installed files |
| --- | --- | --- |
| `k2-unlocked-hardware-bus` (ARMv7) | Hardware Bus | `/usr/sbin/k2-hardware-bus` and its license |
| `k2-hardware-bus` (noarch) | Platform Services | `/etc/init.d/k2-hardware-bus` and `/etc/k2-unlocked/hardware-bus/{recovery,readiness}-v1.conf` |
| `k2-unlocked-klipper` (ARMv7) | Klipper | Klipper's nonblocking Hardware Bus client and existing printer integration |

The Klipper package depends on Application Settings, Config, and the native Hardware Bus package.
The native Hardware Bus package depends on the service package. The Platform Services release manifest records the service
package's version independently of the Hardware Bus component's release.
Neither package installs the other's files.

## Startup and configuration

OpenRC starts Hardware Bus after Application Settings; Klipper requires
the service. The service launches the generic transport with the deployed
policies. Klipper declares the peripheral capabilities from its active
printer configuration when it connects; Hardware Bus verifies the declared
scope before admitting device work.

The daemon runs as `klipper:klipper`, with nice value `-5`, the same normal
scheduling priority as Klipper. The service does not set a real-time
scheduling class or restrict CPU affinity. The daemon exclusively owns
`/dev/ttyS5`; Klipper connects to its private Unix socket at
`/run/k2-hardware-bus/control.sock`. The daemon signals standard OpenRC readiness after its exclusive UART,
listener, and watchdog are initialized. Klipper starts after that event.
There is no shell polling or separate compatibility probe.

The service loads its [deployed recovery policy](../services/k2-hardware-bus/recovery-v1.conf) from
`/etc/k2-unlocked/hardware-bus/recovery-v1.conf`. Hardware Bus validates
the policy and controls which qualified operations may recover. See the
[native component's recovery and scheduling reference](https://github.com/carmanspb/k2-unlocked-hardware-bus/blob/develop/docs/architecture/scheduling-and-recovery.md)
for the protocol decisions; Platform Services supplies the deployed policy.

The [readiness policy](../services/k2-hardware-bus/readiness-v1.conf) configures
bounded deadlines, not sleeps. The native daemon can complete earlier when
observations establish readiness. The initial XY driver readiness cutoff is
1000 ms (valid range 50–5000 ms); CFS topology cutoff is 60000 ms (valid range
1–60000 ms). A cutoff never declares a device ready. Existing physical
protocol/closure constraints and the printer's motion safety authority remain
separate. The initial XY cutoff is provisional until electrical qualification.

## Service actions and package updates

The [System service API](k2-system.md#local-api) coordinates the two OpenRC
services when Hardware Bus is installed. A Klipper restart from the
supported web service controls checks that no print, homing, queued motion or
filament operation is active. It rejects missing or unsafe state evidence.
A known terminal error can be a recovery entry point when these checks pass.

The service then stops Klipper before Hardware Bus, starts Hardware Bus
before Klipper, and reports a failed step rather than forcing startup or
clearing unresolved bus state. The standard Klipper firmware restart retains
its existing client protocol; it does not independently open the peripheral
UART. Firmware upgrade also stops Klipper before Hardware Bus.

Integrated package updates for the transport, service, Klipper, and Config
require a reboot to avoid mixing an old running client with a newly installed
owner. Managed Config provisioning still follows the existing migration
policy. The package feed defers its raw hot-restart trigger for integrated
Config selections until a coordinated package restart is verified. Historical
non-integrated Config packages retain their previous behavior.

## Logs

The assembled [Data Layout](k2-data-layout.md) provisions
`/mnt/UDISK/.k2-unlocked/printer_data/logs/hardware-bus/` with owner and group
`klipper` and mode `0750`. The persistent summary is
`k2-hardware-bus.log`, alongside its midnight-dated rotations within that
directory. Summary files and rotations use mode `0640` with owner and group
`klipper`. Moonraker's existing supplementary Klipper group can read these
files for log downloads, but cannot modify them. Logs are not written into
the Klipper log itself. The support ZIP
collector includes the Hardware Bus log group and retained rotations.
See the distribution's
[log collection guide](https://github.com/carmanspb/k2-unlocked/blob/develop/docs/development/collect-printer-logs.md).
