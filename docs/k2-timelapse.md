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
To adopt the new default on an existing printer, set `minimum_duration = 3`
in its saved file before restarting the recorder.

The two thresholds are inclusive layer counts between 1 and 1,000,000.
Each band's target frame count is `output_fps * (minimum_duration * factor + 1)`.
Prints without layer counts use the short target. Omitted keys use their
defaults. Invalid input logs a warning and restores all defaults in memory.

## Inputs and timing

The recorder subscribes to Moonraker's Unix socket for print_stats state,
filename, info and print duration, plus virtual_sdcard progress. Reconnect restores a fresh
snapshot before handling changes. Print Watch uses the same internal client
with its own connection and remote methods.

With the default settings the selected layer stride is
`floor(total / (15 * (factor * 3 + 1))) + 1`. The factor is 2 through 150
layers, 4 through 900, and 12 above 900. A 100-layer print is eligible for one
frame per layer, for about 6.7 seconds of print footage at 15 fps if every
capture succeeds. Wait for positive Klipper print duration (after initial extrusion),
then capture at layer 1 and positive multiples of the stride. For missing layer
totals, sample at up to 105 distinct file-progress steps. Neither strategy queues old
requests if the camera is busy. A missed update can skip a frame.

Each sample opens /run/k2-unlocked/camera/keyframe.sock and reads one big-endian
uint32 length followed by up to 2 MiB of Annex B IDR data with SPS and PPS.
No decoder, JPEG or video container runs for that job during capture.
The next IDR may arrive after the layer event. No printer motion is requested.

## Completion and recovery

A private job directory in the timelapse scratch root holds video.h264 and an
atomically replaced metadata.json. On restart a matching current print can
continue at the last committed offset. Identity uses the filename, so avoid
restarting the same file with ambiguous print state. Cancellation, print errors and interruptions that return Klipper to standby
queue any saved frames as a partial MP4. Empty captures are discarded. This is not a power-loss guarantee.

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
Allow space for both copies plus 64 MiB. A failed render gets three attempts per
queue wake. A later idle or completion event retries pending jobs. Failed
recordings older than seven days expire on a failed retry. Unmatched scratch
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
