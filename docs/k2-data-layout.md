# k2-data-layout

Prepares managed settings, logs, and platform state on UDISK. It preserves
existing directories and moves entries that block managed paths aside under
unique names. Printer settings and existing backups stay in place.

## Lifecycle

OpenRC runs the job after `localmount`. Before writing, the job verifies the
open mount against the expected block device and checks that it is a writable
ext4 filesystem. After exhausting its mount retries, it fails the service.
Application-settings provisioning waits for a successful run.

The job ensures the managed directories, repairs their ownership and modes,
and creates the G-code and timelapse links. If web selection is enabled, it
exposes the installed Fluidd or Mainsail root at
`/run/k2-unlocked/web/current`. Fluidd is the default.

## Command line and OpenRC configuration

The job has no socket API. In `/etc/conf.d/k2-data-layout`, set
`udisk_device` for a layout that uses a different device. Set
`web_selection=false` for builds that ship neither web client. Set
`layout_uid` and `layout_gid` to the image's managed directory owner
and group if they differ from root. Set `layout_applications` to the
comma-separated list of applications whose settings the image provides.

When invoking the binary directly, `-attempts` and `-interval` control
the mount checks. By default it checks up to ten times, one second apart.
