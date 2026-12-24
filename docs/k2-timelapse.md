# Native timelapse

Use this reference to change, test, or troubleshoot the recorder. It covers
what the service reads from Moonraker and how it budgets, saves, and recovers
a recording.

OpenRC runs `k2-timelapse` as moonraker. K2 System persists the touchscreen
switch as an empty regular file at `/mnt/UDISK/.k2-unlocked/timelapse.enabled`.
Absent means off. The recorder checks the switch before requesting and saving
a sample. Turning it off stops new samples. Already saved frames remain for
completion. A paused print stops requesting frames and retains its scratch directory.
Resuming continues the same clip.

## Configure the recorder

Open `k2-unlocked-services/timelapse.cfg` in the printer configuration folder.
The full path is `/mnt/UDISK/.k2-unlocked/printer_data/config/k2-unlocked-services/timelapse.cfg`.
Application Settings installs the [default file](../services/k2-timelapse/config.cfg)
when missing and keeps existing edits during updates. Restart `k2-timelapse`
while idle or reboot to apply changes. Leave the file out of Klipper includes.

The packaged file describes each setting inline.

| Key | Default | Effect |
| --- | ---: | --- |
| `output_fps` | 15 | Playback frames per second. The recorder saves this value in the job so retries use the same rate. |
| `long_layer_interval` | 30 | Minimum gap in active print seconds before an extra frame. The budget can increase this gap. |
| `minimum_print_duration` | 300 | Minimum active print seconds for publication. Use 0 to publish any nonempty capture. |
| `fallback_frames` | 105 | Extra-frame allowance when the slicer provides no time estimate. The available byte budget can reduce the allowance. |
| `max_capture_mib` | 256 | Per-job ceiling for raw frames. Free space at the start of capture can lower it. |
| `estimated_keyframe_kib` | 48 | Planning size per frame. After capture starts, extra-frame scheduling also accounts for the observed frame size. |

Existing files keep their playback rate. The parser accepts the previous
duration, layer thresholds, and factors for compatibility. Add keys from the
packaged file to override the built-in defaults.

## Inputs and timing

The recorder subscribes to `print_stats.state`, `filename`, `info`,
and `print_duration`, plus `virtual_sdcard.progress`. It uses Moonraker's
`server.files.metadata` method to read the slicer's `estimated_time` in
seconds and `layer_count`. A live `print_stats.info.total_layer` takes
precedence over the file estimate when the recorder sets the budget.

During printing, a layer start requests a frame and resets the gap when
the frame is saved. An extra is due after the configured gap. This lets
a wide layer produce several frames and fast layers produce one each.
Extras leave estimated scratch space for remaining layer starts and can
become less frequent if the saved frames are larger than expected. The raw
byte limit applies to every capture. If storage runs short, capture stops
and the frames already saved remain available for assembly when the print ends.

Until the recorder sees a layer start, it uses the available frame slots
for the fallback even if the file declares a layer count. With a time
estimate, capture uses the active-time interval. Without a time estimate,
samples use evenly spaced G-code file progress, up to the fallback allowance.
After a layer start arrives, the recorder prioritizes layer frames and
counts previously saved fallback frames against the allowance for extras. The recorder waits
for positive Klipper print duration and ignores paused time. It gives new
layers priority over pending extras. Camera availability and missed status
updates can still leave a layer without a frame.

Each sample opens /run/k2-unlocked/camera/keyframe.sock and reads one big-endian
uint32 length followed by up to 2 MiB of Annex B IDR data with SPS and PPS.
No decoder, JPEG or video container runs for that job during capture.
The next IDR may arrive after the layer event. No printer motion is requested.

## Capture budget and disk space

At the first capture opportunity, the recorder reads free space on the
scratch filesystem. It subtracts 64 MiB of headroom and budgets up to
one-third of the remainder for raw frames. That leaves twice the raw
allowance for assembly. The configured raw ceiling still applies. For
example, the full 256 MiB allowance requires at least 832 MiB free when
capture starts.

The recorder divides the raw allowance by the estimated frame size, rounds
down, and reserves one estimated frame per expected layer. With an estimated
print time, it starts with one extra for each configured interval, rounded
up. It reduces that number to fit the remaining estimated frame slots. If
needed, it increases the interval to spread the extra slots across the
estimated duration. A layer capture resets the gap before the next extra.

For a 48-hour print with 1,200 expected layers and the full default raw
allowance, the plan has 5,461 estimated frame slots. It reserves 1,200 for
layers and allows up to 4,261 extras with a minimum gap of 41 seconds.
Actual layer timing and frame sizes determine how many frames the recorder
saves.

The recorder checks space again before appending a frame and before rendering.
FFmpeg receives an output limit based on the space available at render time.
The recorder checks the final frame count before publishing. Concurrent
writes and larger frames can still reduce the number of frames saved.

## Completion and recovery

A private job directory in the timelapse scratch root holds video.h264 and an
atomically replaced metadata.json. On restart a matching current print can
continue at the last committed offset. Identity uses the filename, so avoid
restarting the same file with ambiguous print state. Cancellation, print errors and interruptions that return Klipper to standby
queue saved frames as a partial MP4 if the active print duration meets the
configured minimum. Short and empty captures are discarded. This is not a power-loss guarantee.

Finishing a job moves the directory to the ready queue. OpenRC writes recorder
startup, camera and rendering diagnostics to the printer system log under
`k2-timelapse`. The assembled data layout grants the moonraker group read access
to the top-level `.k2-unlocked` directory for the recorder’s rooted file lookups. A serial worker uses
FFmpeg to write H.264 MP4 files at the configured frame rate. For 720p and
1080p captures, it prepends one second of the K2 Unlocked banner and
`k2unlocked.org`, then cuts straight to the first captured frame. The two
pre-encoded H.264 assets are embedded in the recorder binary and trimmed to the
output frame count. FFmpeg encodes the opener and capture together into a
single `avc1` video stream with `yuv420p` for phone playback. Other resolutions
keep the captured video through stream copy. Both paths put the MP4 index at
the front for playback before the download completes.
A new print leaves earlier
finalization running. The worker checks FFmpeg completion and frame count,
publishes the MP4 with a no-overwrite hard link on UDISK, then removes scratch.
It embeds the last captured print frame as the MP4 cover and also saves a
matching JPEG for clients that read a separate cover. For new recordings the
recorder decodes only the final captured keyframe and attaches its JPEG in the
same FFmpeg pass that writes the video. Older recovered recordings use a seek
near the end and a second stream copy. A preview failure is logged and
the MP4 is still published.
Timelapse runs at OpenRC nice level 15 so printing and camera services take
priority under CPU contention. Override `timelapse_nicelevel` in
`/etc/conf.d/k2-timelapse` when needed. FFmpeg decoding, filtering and video
encoding use one thread each. The intro remains compatible with the captured
stream; assembly still re-encodes it when required by the existing format.
Render attempts receive at least five minutes and scale with frame count up
to two hours. A timed-out attempt keeps its raw frames and waits for a later
queue trigger or the OpenRC retry command instead of immediately repeating
three expensive attempts.

## Retry a recording after freeing space

The recorder logs capture and render failures under the `k2-timelapse` tag.
A capture that runs out of room keeps the frames already saved and joins the
ready queue when the print ends, provided it meets the minimum print duration.
Render failures caused by low space also keep their raw frames.

1. Free space on UDISK. Keep the job's raw data in the timelapse scratch
   directory so the worker can assemble it.
2. On the printer, run `rc-service k2-timelapse retry` while the service is
   running. OpenRC signals the recorder to wake the existing render worker.
3. Check the service log for `saved timelapse` and verify that the MP4
   appears in the timelapse library. If `insufficient timelapse space`
   persists, free more space and retry.

The worker retries ready jobs after startup and later idle or completion
events. A render wake makes up to three attempts. Failed recordings older
than seven days expire on a failed retry unless the failure is due to low
space or an exhausted render budget. The recorder cleans unmatched scratch directories older than one day
during startup.

## Deployment

Deploy the recorder, Camera socket, K2 System, Moonraker, touchscreen and
printer profiles together. Remove the old [timelapse] section, timelapse.cfg
include and slicer capture commands from customized setups. Enable recording
on the touchscreen. To roll back, restore the previous packages and config
together between prints. Keep existing MP4 files.

## Verify recorder changes

Install FFmpeg and ffprobe for the host tests. Run
`go test -race -count=1 ./services/k2-timelapse` to check capture timing,
the 48-hour budget, and manual recovery from a simulated low-space render
failure. To exercise the real keyframe socket with synthetic video, set
`K2_TEST_CAMERA` to the absolute path of the native Camera host executable
before running the same command.

On hardware, verify camera keyframe cadence on fast layers and a packed
plate, storage use during assembly, and the OpenRC retry action after a
low-space failure.

## Release packaging

The platform services manifest tracks `k2-timelapse` separately from Print
Watch and K2 System. Its first base version is `1.0.0`. Release channel
selection applies the prerelease suffix. Subsequent releases use the
service's history and the inputs under services/k2-timelapse,
openrc/k2-timelapse and shared Go dependencies. The package feed installs
the binary, default configuration and OpenRC script as the `k2-timelapse` APK.
