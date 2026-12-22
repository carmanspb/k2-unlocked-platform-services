# Native timelapse

OpenRC runs `k2-timelapse` as moonraker. K2 System persists the touchscreen
switch as an empty regular file at `/mnt/UDISK/.k2-unlocked/timelapse.enabled`.
Absent means off. The recorder checks the switch before requesting and saving
a sample. Turning it off stops new samples. Already saved frames remain for
completion. A paused print stops requesting frames and retains its scratch directory.
Resuming continues the same clip.

## Editing the recorder

Open `k2-unlocked-services/timelapse.cfg` in the printer configuration folder.
The full path is `/mnt/UDISK/.k2-unlocked/printer_data/config/k2-unlocked-services/timelapse.cfg`.
Application Settings installs the [default file](../services/k2-timelapse/config.cfg)
when missing and keeps existing edits during updates. Restart `k2-timelapse`
while idle or reboot to apply changes. Leave the file out of Klipper includes.

The packaged file describes each setting inline. The default is 15 playback
frames per second, one extra frame after 30 active seconds without a capture,
a five-minute minimum print duration, a 105-frame allowance without an estimate,
a 256 MiB per-print raw capture limit, and a 48 KiB frame-size estimate. Existing
files keep their playback rate. The previous duration, thresholds and factors are accepted for
compatibility. Add the new keys from the packaged file to override their defaults.

## Inputs and timing

The recorder subscribes to Moonraker for print state, layer changes, active
print duration and file progress. It looks up the slicer's estimated time
and total layer count before the first capture. Live layer totals take
precedence when available. The recorder plans one sample per reported layer
start and a separate allowance of one extra per configured interval of
estimated print time. The plan allows room for the raw frames, twice their
size for rendering, and 64 MiB of free-space headroom. It lengthens the
interval for extras if the estimated frames would exceed the raw allowance.
For a 48-hour print with 1,200 reported layers and enough free space for the
default cap, that starts with an allowance of 4,261 extras and a 41-second
minimum gap between them.
The recorder stores the plan and playback rate with the job so it can resume
with the same allowance.

During printing, a layer start requests a frame and resets the gap when
the frame is saved. An extra is due after the configured gap. This lets
a wide layer produce several frames and fast layers produce one each.
Extras leave estimated scratch space for remaining layer starts and can
become less frequent if the saved frames are larger than expected. The raw
byte limit applies to every capture. If storage runs short, capture stops
and the frames already saved remain available for assembly when the print ends.

With a time estimate and no layer events, the same active-time interval
drives capture. Without either input, samples use evenly spaced G-code
file progress, up to the configured fallback allowance. The recorder waits
for positive Klipper print duration and ignores paused time. It gives new
layers priority over pending extras. Camera availability and missed status
updates can still leave a layer without a frame.

Each sample opens /run/k2-unlocked/camera/keyframe.sock and reads one big-endian
uint32 length followed by up to 2 MiB of Annex B IDR data with SPS and PPS.
No decoder, JPEG or video container runs for that job during capture.
The next IDR may arrive after the layer event. No printer motion is requested.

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
A failed render gets three attempts per queue wake. A later idle or completion
event retries pending jobs. After freeing space, run
`rc-service k2-timelapse retry` on the printer to assemble queued captures
without restarting the service. Read the service log for the result. Low-space
failures retain their raw frames. Other failed recordings older than seven days
expire on a failed retry. Unmatched scratch
directories older than a day are cleaned during startup.

## Deployment

Deploy the recorder, Camera socket, K2 System, Moonraker, touchscreen and
printer profiles together. Remove the old [timelapse] section, timelapse.cfg
include and slicer capture commands from customized setups. Enable recording
on the touchscreen. To roll back, restore the previous packages and config
together between prints. Keep existing MP4 files.

For a synthetic integration test set K2_TEST_CAMERA to the absolute path of
the native Camera host executable and run
`go test -race -count=1 ./services/k2-timelapse`. FFmpeg and ffprobe are
required. Printer keyframe cadence, resource usage and interrupted-write
recovery still need hardware qualification.

## Release packaging

The platform services manifest tracks `k2-timelapse` separately from Print
Watch and K2 System. Its first base version is `1.0.0`. Release channel
selection applies the prerelease suffix. Subsequent releases use the
service's history and the inputs under services/k2-timelapse,
openrc/k2-timelapse and shared Go dependencies. The package feed installs
the binary, default configuration and OpenRC script as the `k2-timelapse` APK.
