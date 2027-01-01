# K2 Hardware Bus service

Platform Services owns the native Hardware Bus startup configuration.
The independently built `k2-unlocked-hardware-bus` package owns the executable
at `/usr/sbin/k2-hardware-bus`; this service package installs the OpenRC
definition and the recovery policy at
`/etc/k2-unlocked/hardware-bus/recovery-v1.conf`.

The service starts after Application Settings and before Klipper. It reads
the model from the existing System API (K2 Plus or K2 Pro), creates the private
runtime directory and launches the native transport under the `klipper`
account at the same normal scheduling priority as Klipper. An unsupported
model fails startup instead of assuming a different printer's motor layout.

The daemon exclusively owns `/dev/ttyS5`. Klipper connects to
`/run/k2-hardware-bus/control.sock` and retains print motion and protection
logic. The daemon starts normal operation only when its owned socket is
available; startup does not issue a separate compatibility probe.

Persistent logs use
`/mnt/UDISK/.k2-unlocked/printer_data/logs/hardware-bus/k2-hardware-bus.log`
and retained dated rotations. The assembled Data Layout provisions this
directory. The support ZIP collector includes these logs.

Install package updates together through the reviewed K2 Unlocked package
feed. The first integrated transport transition requires a reboot to avoid
running a mismatched old client and new UART owner.
