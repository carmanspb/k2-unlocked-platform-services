# K2 boot cleanup

`k2-boot-cleanup` is an OpenRC one-shot for normal K2 Unlocked firmware.
It starts after Alpine mounts local storage. Platform Services ships both the
OpenRC definition and the cleanup executable. The image supplies the standard
U-Boot environment utilities and the board's environment configuration.

The executable uses the installer's device-bound record and the bootloader
state to identify a consumed request, including one left by an earlier boot.
It restores only the temporary handler fields, checks the environment readback,
and then removes the saved intent. The persistent default slot stays selected. The service recognizes the normal
MMC boot handler and the earlier developer handler forms. It checks the
exact route against the saved environment; a journal alone does not authorize
restoring an arbitrary handler.

The current installer uses semicolons in the selector helper and sets
`boot_fastboot=run k2_compat_load k2_compat_boot boot_normal`. The cleanup
service must recognize that exact route. Older `&&` records remain recognized
for cleanup even though the stock bootloader cannot execute them as command
chains.

To inspect the saved default and temporary handler without changing them, use
the image's environment configuration explicitly:

```sh
fw_printenv -c /etc/k2-unlocked/fw_env.config boot_partition root_partition boot_fastboot
```

The default `/etc/fw_env.config` path is not supplied by this image. A failure
without `-c` does not establish that the boot environment is unreadable.

The service first reads the stock-compatible RTC `flag` attribute. If that
attribute is absent on K2 Plus or K2 Pro, the service validates the board,
RTC device, and register region, then discovers the unique NVMEM provider
under that device. It does not assume a fixed provider index. This fallback
checks word 6 (byte offset 24) of the 32-byte general-purpose register bank, as specified by
`gpr_cur_pos = <6>` in the stock K2 Plus and K2 Pro device trees. The
[official K2/K2 Pro V1.1.7.0 OTA image](https://file2-cdn.creality.com/file/d3d412e4979dfdcebe776a03cdd4e50d/CR0CN200400C10_R_202609111634_ota_img_V1.1.7.0.img) confirms the K2 Pro mapping.
The [Allwinner RTC developer guide](https://docs.100ask.net/linux-manual/sdk-develop/bsp-driver/rtc/)
defines that property as the reboot-flag register index. The
[mainline sun6i RTC provider](https://codebrowser.dev/linux/linux/drivers/rtc/rtc-sun6i.c.html)
exposes this register bank through NVMEM. The service reads the word without
writing RTC state, requires a zero flag before restoring the boot environment,
and stops on an invalid read or unqualified board. Both models retain the
legacy flag path when it is available.

An armed RTC request stays in place. Older journals without device binding
remain available to the installer recovery workflow. Unrecognized or mismatched state leaves the
journal available for inspection, and OpenRC records the failure. Networking and
the touchscreen can start independently of this check.

Developer trial images use their own startup service. Compatibility Check
manages its diagnostic requests from its stock-side workflow.
