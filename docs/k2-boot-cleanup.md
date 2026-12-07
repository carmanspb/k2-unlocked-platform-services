# K2 boot cleanup

`k2-boot-cleanup` is an OpenRC one-shot for normal K2 Unlocked firmware.
It starts after Alpine mounts local storage. Platform Services ships both the
OpenRC definition and the cleanup executable. The image supplies the standard
U-Boot environment utilities and the board's environment configuration.

The executable uses the installer's device-bound record and the bootloader
state to identify a consumed request, including one left by an earlier boot.
It restores only the temporary handler fields, checks the environment readback,
and then removes the saved intent. The persistent default slot stays selected.

An armed RTC request stays in place. Older journals without device binding
remain available to the installer recovery workflow. Unrecognized or mismatched state leaves the
journal available for inspection, and OpenRC records the failure. Networking and
the touchscreen can start independently of this check.

Developer trial images use their own startup service. Compatibility Check
manages its diagnostic requests from its stock-side workflow.
