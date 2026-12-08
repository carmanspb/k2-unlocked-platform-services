# k2-bootsplash

Plays the bundled 800 × 480 startup GIF on the Linux framebuffer while
OpenRC starts the rest of the image. The job exits after handing over the
display or drawing its final status. OpenRC starts the renderer in the
background so other jobs can continue. After successful handoff or the final
ready screen, the renderer marks its OpenRC service stopped before exiting.
An unsuccessful render still exits with an error and remains a failure for
OpenRC to report.

## Lifecycle and handoff

In assembled mode, the touchscreen prepares its first frame, connects to
`/run/k2-unlocked/display.sock`, and sends `display.ready\n`. It waits for
`display.released\n` before drawing. The service unmaps the framebuffer
before sending that acknowledgement. Its last frame stays visible during
handoff. Set `display_gid` in the OpenRC config to grant a trusted
touchscreen group access to the socket.

Developer Boot requires no display socket. It reads OpenRC job state
from `/run/openrc`. To enable this mode, set `splash_mode=developer` in
`/etc/conf.d/k2-bootsplash`. Set `developer_jobs` to the comma-separated
OpenRC jobs required by the image. The default waits for `k2-network`
and `k2-dev-wifi`. The service draws **Developer Boot ready** once these
jobs succeed. It draws **Startup error** on startup failure or timeout.

The service package installs its bundled GIF at
`/usr/share/k2-unlocked/boot-splash.gif`. Use
`-asset`, `-framebuffer`, `-stride`, or `-socket` to change those paths.
The default deadline is two minutes. Set `-timeout` to override it.

The bundled asset comes from the [K2 Unlocked Platform splash GIF](https://github.com/carmanspb/k2-unlocked-platform/blob/59a8deb/platform/rootfs/profiles/system/assets/boot-splash.gif).
