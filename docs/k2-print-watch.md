# Print Watch developer guide

`k2-print-watch` monitors the upward bed movement used for debris inspection.
Klipper calls its start and end methods through Moonraker. Between those events,
the service requests fresh chamber-camera AI frames, runs one model at a time,
and reports debris after two consecutive scores reach the configured threshold.
It does not poll printer state. Klipper owns the response to an obstruction;
this service does not move or pause the bed.

## 1. Build the service package

| Installed file | Purpose |
| --- | --- |
| `/usr/sbin/k2-print-watch` | Go controller and Moonraker agent |
| `/usr/lib/k2-unlocked/print-watch/runner` | Static ARMv7/NEON NCNN runner |
| `/etc/init.d/k2-print-watch` | OpenRC service |
| `/mnt/UDISK/.k2-unlocked/printer_data/config/k2-unlocked-services/print-watch.cfg` | Live configuration |

From this repository's root, build the ARMv7 package:

```sh
python3 .github/scripts/package-services.py /tmp/platform-service-build
tar -tzf /tmp/platform-service-build/k2-platform-services-linux-armv7.tar.gz \
  | grep 'print-watch'
```

The build fetches pinned native sources and an ARMv7 musl toolchain, then
packages the Go controller, static NCNN runner, OpenRC script, configuration,
and native library notices. Package Feed installs those files into the
assembled firmware. No model weights are included. For an offline build, set
`K2_PRINT_WATCH_RUNNER` to a prebuilt static ARMv7 runner path.

## 2. Prepare and install a compatible model

Export the model to NCNN `.param` and `.bin` files on a development machine.
The runner accepts a JPEG or 640 × 360 NV12 frame for each request, converts it to RGB,
normalizes with ImageNet mean and standard deviation, and expects one output
logit. The Go controller applies sigmoid and compares the resulting score
with `threshold` on two consecutive frames. Verify scores and two-frame
decisions against the source model before installing the export.

Install the verified pair as
`/usr/share/k2-unlocked/print-watch/bed-debris.param` and
`/usr/share/k2-unlocked/print-watch/bed-debris.bin`. The configured
`model_path` is the common path without an extension. Choose `threshold`
from evaluation of the installed model. Keep debris identification disabled
until both files and the Klipper result endpoint are installed. The OpenRC
service remains enabled and running.

## 3. Configure and start

All external endpoints and Moonraker method names are in
[`config.cfg`](../services/k2-print-watch/config.cfg). Package Feed installs
it as a bundled default, and K2 application settings provisions the live
`k2-unlocked-services/print-watch.cfg` file. On the printer, edit that file
after supplying the model. The
camera URL uses the local `/webcam/api/ai/frame.jpeg?src=chamber` proxy
route. `camera_nv12_url` and `failed_print_camera_nv12_url` default to
`/webcam/api/ai/frame.nv12?src=chamber` for inference. A failed NV12 request
ends that inspection with a camera error. When diagnostic capture is enabled,
the service uses JPEG for a full-sweep capture. Bed-debris alert capture keeps
the NV12 input. The result URL points to Klipper's debris webhook through Moonraker.
Check the camera and result URLs, method names, model path, threshold, and
timeouts for this printer. Leave `enabled=false` initially.

OpenRC reads optional `print_watch_config` and `print_watch_cpu` values
from `/etc/conf.d/k2-print-watch`. The default affinity is CPU 1. `taskset`
pins both Go and its child runner. Config and affinity changes require a service restart;
avoid restarting during a print or active inspection.

```sh
rc-service k2-print-watch start
rc-service k2-print-watch status
rc-update add k2-print-watch default
```

Assembled firmware enables the OpenRC service at boot. Use `rc-update` for
a manual installation. The process stays running even when debris detection
is disabled, without loading weights.

## 4. Verify the integration and enable detection

Use Moonraker's `/server/extensions/request` endpoint to request
`print_watch_camera_probe` and confirm that it returns an image size and
latency without loading a model.

```sh
curl -sS -X POST http://127.0.0.1:7125/server/extensions/request \
  -H 'Content-Type: application/json' \
  -d '{"agent":"k2-print-watch","method":"print_watch_camera_probe","arguments":{}}'
```

Send a newline-terminated `{"version":1,"method":"print_watch.set","params":{"feature":"bed_debris","enabled":true}}`
to `/run/k2-unlocked/print-watch/control.sock`. The same request with
`enabled:false` stops an active check and unloads the model. Read the current
toggle state with `{"version":1,"method":"print_watch.get","params":{"feature":"bed_debris"}}`.
An example response is `{"result":{"feature":"bed_debris","available":true,"enabled":true}}`.
The OpenRC service creates a runtime directory accessible to the touchscreen
group and starts the socket before connecting to Moonraker.

Trigger a controlled bed-rise inspection. Request `print_watch_status` using
the command in the event contract below, and check the service log for model
load, frame, detection, notification, and unload results. Disable detection
before replacing a model. To roll back,
stop the service, restore the prior `.param` and `.bin` pair and its
threshold, then start the service again.

## Event and result contract

The service identifies to Moonraker as `k2-print-watch` and registers the
configured `start_method` and `end_method` as remote methods. Klipper
sends start just before the monitored rise and end when it stops. Only one
inspection runs at a time. Start loads the model; end, shutdown, or Moonraker
disconnect unloads it. The next camera JPEG is requested only after the
previous one finishes inference, so there is no image queue.

After two consecutive scores at or above `threshold`, the service POSTs
`{}` to `result_url` once. The endpoint must return a 2xx response
containing `{"result":{"accepted":true}}`. The service does not assume an
HTTP success means Klipper paused. `observe_only: true` records detections
without sending the POST.

The configured `status_method`, `feature_method`, `enabled_method`, and
`probe_method` are available through the same Moonraker endpoint:

```sh
curl -sS -X POST http://127.0.0.1:7125/server/extensions/request \
  -H 'Content-Type: application/json' \
  -d '{"agent":"k2-print-watch","method":"print_watch_status","arguments":{}}'
```

`print_watch_set_enabled` accepts `{"feature":"bed_debris","enabled":true}` or
`{"feature":"bed_debris","enabled":false}` as `arguments`. The setting is
saved to the live `k2-unlocked-services/print-watch.cfg` file and restored on
restart. The same applies to `feature:"failed_print"`.
`print_watch_camera_probe` requests
one configured AI frame and reports size and latency without loading a model.
Pass `{"format":"jpeg"}` or `{"format":"nv12"}` as probe arguments to
measure one format explicitly without changing the service configuration. Status
reads do not drive monitoring.

## Feature switches and failed-print monitoring

The touchscreen uses Print Watch's local socket API:

| Method | Parameters | Result |
| --- | --- | --- |
| `print_watch.get` | `feature: "bed_debris"` | Live `feature`, `available`, and `enabled` from Print Watch; a transport error if the agent cannot be reached. |
| `print_watch.set` | `feature: "bed_debris"`, `enabled` (boolean) | Applied `feature`, `available`, and `enabled`, or an error if the agent cannot apply the change. |
| `print_watch.get` | `feature: "failed_print"` | Live availability and enabled state. Availability requires a configured result URL and installed `.param` and `.bin` model files. |
| `print_watch.set` | `feature: "failed_print"`, `enabled` (boolean) | Enables or disables failed-print monitoring while keeping the service running. Enabling during a prepared, running print restores an unlit chamber and starts monitoring immediately. A paused print waits for resume. Enabling without model files leaves it unavailable. |

`enabled` controls bed-debris identification; `failed_print_enabled` controls
failed-print identification. The `print_watch.set` method changes the running
service and saves the requested value in the live config. If the config cannot
be saved, the API returns an error and keeps the previous switch value.
Disabling cancels an active check and unloads
its model. The socket is ready independently of Moonraker registration.
Reading a switch or changing its value leaves the OpenRC service running.
The Moonraker feature methods and K2 System relay continue to serve older
touchscreen builds.

Print Watch registers `failed_print_start_method` and
`failed_print_end_method` with Moonraker. They default to
`print_watch.print_start` and `print_watch.print_end`. The service maps the
old bundled names `print_watch.print_started` and `print_watch.print_ended`
to these defaults in memory. It accepts the retired
`failed_print_layer_method` setting in saved configurations for upgrades and
rollbacks.

For layer timing, Print Watch subscribes to Klipper's `print_stats.info`
through Moonraker. It uses the layer in the initial snapshot as a baseline.
Each subsequent increase in `current_layer` while printing triggers the
adaptive scheduler once.

Klipper sends print start after homing and heating and print end on completion
or cancellation. When detection is enabled, print start loads the model.
Until the first layer advance, the service captures a frame every
`failed_print_capture_interval_ms` (5 seconds by default), beginning one
interval after the monitor starts. Timed captures leave the layer count and
duration history unchanged. No slicer metadata or position tracking is required.

A layer advance replaces the timer schedule and triggers an
immediate capture. After a completed layer, the service retains up to four
recent durations and uses the shortest as its next estimate. If the estimate
is at least `failed_print_min_layer_ms`, it divides the estimated duration
into equal intervals as close as possible to `failed_print_capture_interval_ms`
(within 80–120% of that interval), excluding the predicted end. For example,
with 10 and 5 seconds, an estimate of 9 seconds schedules one capture at 0;
10 seconds schedules 0 and 5; 13 seconds schedules 0, 4.33, and 8.67.
The next layer advance cancels the old schedule. If layers stop advancing, timed
captures resume one interval past the predicted end, at least
`failed_print_min_layer_ms` after the last layer start. For a first layer
with no duration history, this means 10 seconds after its start by default,
then every 5 seconds. There is no Moonraker polling.
Status and logs include the last completed layer duration, estimate, and
planned capture offsets for tuning.

The full-frame classifier-QAT INT8 model uses a default failure probability
of 0.67. Bed debris still uses 0.75. Install the model with the matching
Print Watch and application settings packages. The scoped update migrates
the previous bundled `failed_print_threshold=0.75` line to 0.67, retaining
the other live settings. An identical hand-written line is indistinguishable
from that old default. A different value or explicit legacy JSON value wins.
To retain 0.75, set it after the upgrade. With an FP32 rollback, restore the
previous settings backup or explicitly set 0.75.

If a score reaches `failed_print_threshold`, the service requests a second
camera frame immediately after inference. It sends one empty JSON notification
to `failed_print_result_url` only when the confirmation frame also crosses
the threshold. `failed_print_observe_only=true` records the detection without
notifying. By default, the service POSTs `{}` to
`/printer/print_watch/failed`. Klipper schedules its existing `PAUSE` command
and runs it only if the print is still active when the command executes. The
endpoint uses the same `{"result":{"accepted":true}}` response contract as
debris detection; acceptance does not guarantee that `PAUSE` ran. A rejected or
timed-out notification leaves monitoring active. Fresh two-frame detections
can retry delivery after an exponential delay, starting at the capture interval
(at least one second) and capped at 30 seconds. Accepted notifications are not
retried by that monitor session. Acceptance unloads the failed-print model
while retaining the print session. Resuming a paused print starts a fresh
monitor so a later failure can be detected. Observe-only monitoring stays
loaded. Print end or feature disable also unloads the model.
Bed-rise inspection takes priority: it unloads the failed-print model before
loading debris detection, then resumes failed-print monitoring afterward.
Only one runner is resident at a time.

The default failed-print model path is
`/usr/share/k2-unlocked/print-watch/failed-print` (the `.param` and `.bin`
pair). The separate `k2-print-watch-model-failed-print` package includes
`failed-print-manifest.json`. Its MobileNetV4 model takes a 640 × 360 RGB
frame with ImageNet normalization and returns a failure probability. The
service compares this score directly with the configured threshold. Older
custom models without a manifest still use a logit. The default threshold
has not been qualified on a printer.

## Diagnostics

Set `capture_dir` to a writable directory on `/mnt/UDISK` to save JPEGs,
`frames.jsonl`, and `summary.json` in a private `rise-*` directory for
each inspection. An empty `capture_dir` disables capture. The
`capture_max_frames` limit or a capture write failure stops capture, not
inference. Remove captures after review; they are not release assets.
Set `failed_print_capture_dir` to capture frames and metadata in a separate
`print-*` directory during print-monitoring trials. The same
`capture_max_frames` bound applies.

Failed-print threshold capture defaults to
`failed_print_threshold_capture_dir=/mnt/UDISK/.k2-unlocked/scratch/print-watch/failed-print-threshold`.
It saves the exact input for each score at or above `failed_print_threshold`,
including crossings that the next frame does not confirm. With full diagnostic
capture disabled, the normal NV12 input stays active; enabling
`failed_print_capture_dir` instead saves the JPEG inputs used for that trial.
A private `failed-print-threshold-*` directory is created on the first qualifying
score. `frames.jsonl` records input filenames, scores and timestamps. Print end
writes `summary.json`. These files remain available after service restarts and
reboots until removed after review.

Threshold capture is confined to the verified writable UDISK partition under
`/mnt/UDISK/.k2-unlocked/scratch/print-watch/`; `/tmp`, RAM filesystems and
symlinks escaping UDISK are rejected. Frames are written directly from the
inference buffer without an in-memory image queue. Capture stops at
`capture_max_frames` saved inputs per print (512 by default), a conservative
128 MiB budget across retained captures in the configured directory, or less
than 64 MiB free-space headroom. Metadata and summary space are reserved too.
Existing captures are counted after restarts. No captures are automatically
deleted. Storage errors and limits stop capture for the rest of that print,
log the reason and expose it as `threshold_capture_error` in failed-print
status; inference and two-frame detection continue. Status also reports
`threshold_captured_frames` and `threshold_capture_dir`.

An empty `failed_print_threshold_capture_dir` disables this capture. Saved
configurations without the key receive the default UDISK path; add an empty
key to opt out. Remove reviewed captures to release the retention budget.

To replay the exact input that caused a bed-debris alert, leave `capture_dir`
empty and set `bed_debris_alert_capture_dir` to an absolute, writable path
on `/mnt/UDISK`. The normal NV12 camera route stays active. After the first
alert in each inspection, the service saves the two triggering 640 × 360
NV12 frames and `summary.json` in a private `bed-debris-alert-*` directory.
The summary includes the threshold, frame numbers, timestamps, scores and
notification result. Its frame numbers correspond to the `frame-####.nv12`
filenames. In normal operation the service writes the files after it sends the
Klipper notification. If the write fails, the notification result stays intact
and the service logs the capture error. Keep the setting empty when the
diagnostic capture is complete and remove captures after review.

`alerts` counts two-frame **model detections**, including observe-only
checks and notifications Klipper rejects. Check `notify_accepted` and
`notify_error` for the notification outcome. Frame records include camera
and inference milliseconds, JPEG decode, preprocessing, and NCNN microseconds,
and process CPU and peak RSS. Resource sampling occurs only when capture is
enabled. Go accepts both the timed runner response and the previous
logit-only response; old runners cannot supply stage timings.

## Development checks and release

Go builds without cgo. The native runner statically links NCNN `20261020`
and libjpeg-turbo `3.2.0` for ARMv7/NEON with OpenMP disabled and one
inference thread. [`build-release.sh`](../services/k2-print-watch/runner/build-release.sh)
fetches checksum-pinned sources and the Bootlin ARMv7 musl toolchain, then
calls [`build-armv7.sh`](../services/k2-print-watch/runner/build-armv7.sh).
For an offline build, set `CROSS_BIN`, `NCNN_SRC`, `NCNN_BUILD`,
`JPEG_SRC`, and `JPEG_BUILD` to matching prebuilt inputs. Native library
notices ship with the service payload.

The Platform Services packager publishes the Go binary, runner, init file,
config, and notices as a versioned service payload and combined ARMv7
archive. Package Feed maps these into the APK. K2 Unlocked assembles the
approved feed. The model pair is a separate release-build input and must be
verified before enabling the service.

```sh
python3 -B -m unittest discover -s tests
test -z "$(gofmt -l .)"
for script in openrc/*/init; do sh -n "$script"; done
go vet ./...
go test -race ./...
```

## Suspected no extrusion

The camera-independent detector is off by default. All settings below belong
in the existing `[print_watch]` service configuration in
`printer_data/config/k2-unlocked-services/print-watch.cfg`. Changes take
effect when the service restarts. The
`no_extrusion` feature can be turned on or off live in the touchscreen
Features → Print Watch submenu, first-run Experimental features step, or the same Print Watch
`get` and `set` feature controls used for model detection. These controls
persist `no_extrusion_enabled` and clear comparison evidence on each change.
Calculation starts with the first comparable sample after Klipper has
estimated executed deposition following `PRINT_WATCH_START`. Preparation,
priming and travel alone cannot start a comparison window.

The agent also subscribes to Klipper's print state. After a service restart,
camera monitoring resumes for a print that has finished preparation. If the
print is paused when the service starts, monitoring begins after it resumes.
A monitor that stopped after a runner error can restart on a later print
start or resume event, preserving its session history and diagnostics. It
does not repeatedly reload a failing runner between those events.

The detector reports through the service log
and the `no_extrusion` field of `print_watch_status`. A qualified episode
produces one event. The event includes the zero-based global CFS slot, sample
age, extrusion source, both distances, and the confirmation span.

| Setting | Default | Meaning |
| --- | ---: | --- |
| `no_extrusion_enabled` | false | Enable observation |
| `no_extrusion_window_seconds` | 8 | Minimum length of each comparison window in seconds |
| `no_extrusion_confirmation_windows` | 3 | Minimum number of consecutive short windows |
| `no_extrusion_min_forward_mm` | 12 | Minimum estimated executed deposition extrusion per window, in mm of filament |
| `no_extrusion_min_deposition_fraction` | 0.35 | Minimum fraction of window time spent depositing |
| `no_extrusion_slack_mm` | 20 | Fixed buffer and timing allowance in mm, applied once per confirmation span |
| `no_extrusion_min_travel_ratio` | 0.5 | Minimum measured travel per mm of estimated executed extrusion before slack |
| `no_extrusion_max_sample_age_seconds` | 3 | Maximum CFS sample age and maximum gap between comparable samples |
| `no_extrusion_max_reverse_mm` | 3 | Largest plausible reverse encoder change per sample, in mm |
| `no_extrusion_max_travel_mm_per_second` | 100 | Plausibility limit for forward jumps, with the fixed slack allowed for burst updates |

Each qualifying window adds evidence while measured travel falls below the
configured fraction of estimated executed extrusion. The accumulated shortfall
must exceed the slack allowance across the span. A healthy qualifying window
clears the evidence and re-arms a reported episode. Pauses, ineligible motion,
and stale or missing samples interrupt the comparison. A purge clears
accumulated shortfall and starts a fresh baseline so its filament travel
cannot serve as recovery evidence. Job and tracking
identity changes and counter discontinuities require a fresh baseline.
The event cannot identify the physical cause of the shortfall.

The service sends one JSON POST per confirmed episode to
`http://127.0.0.1:7125/printer/print_watch/no_extrusion` by default. The
payload includes the event fields, print session, CFS tracking epoch and
telemetry generation.
Klipper verifies the current print and tracking identity before scheduling
the existing PAUSE command and emitting the “Filament may not be extruding”
dialog. It acknowledges a scheduled pause with `{"result":{"accepted":true}}`.
The touchscreen shows a dedicated screen with Continue print and Cancel print.
Failed delivery is recorded in service status. An explicitly empty
`no_extrusion_result_url` leaves the detector in log-only mode.

### Telemetry and printer qualification

The agent adds `print_watch_motion.sample` to its existing Moonraker
`printer.objects.subscribe` request and receives `notify_status_update`
messages. Klipper uses the existing CFS poll cadence of 1 second while tracking
and 5 seconds while idle. It timestamps the request and response for
`CMD_ENCODER` (`0x0E`, payload `01`, success payload a big-endian float)
from the CFS following the verified physical slot. The Klipper host represents
the value in mm and uses the tracking owner's slot and epoch. The K2 Plus stock
master-server reads the CFS `measuring_wheel` field. RFID records, spool
consumption estimates, and CFS motor commands are separate signals.

Klipper's source is the active extruder trajectory clipped to the MCU's
estimated print time at the midpoint of the CFS request. It includes the
planned acceleration, cruise and deceleration phases that have elapsed.
Pressure advance can change instantaneous motor position. The result represents
estimated executed deposition in mm of filament. The bridge accepts direct
virtual-SD G0/G1 moves and G2/G3 moves when Klipper's arc module is present.
It uses the transformed motion so absolute E, relative E, and G92 coordinate
resets use the same measurement path. Retraction recovery is deducted,
including G10/G11 with Klipper firmware retraction. TYPE and FEATURE markers
identify deposition roles from Creality Print, OrcaSlicer, PrusaSlicer and
Cura. Unrecognized roles, unmarked toolpaths, and streamed or custom motion
that cannot be attributed to deposition provide no comparable evidence.

For hardware verification, compare encoder samples with physical filament
travel on the K2 Plus and K2 Pro. Verify timing, resets, reconnects, and slot
transitions on each supported CFS firmware version. Print Watch defaults to decreasing encoder values for forward feed, matching
the live CFS trace. It learns the opposite direction from two consecutive
healthy deposition windows and keeps the result for the current tracking
path. The service does not write the learned direction to the printer config. External spools and paths
without comparable encoder and Klipper motion telemetry are unsupported.

For tuning, record timestamped `print_watch_motion` notifications during healthy
prints across representative speeds, layer patterns and CFS slots. Replay
windows and measure the largest healthy value of
`minimum_travel_ratio × forward_mm − measured_travel_mm`, including normal
buffer fill cycles and burst updates. Set fixed slack above the healthy
deficit, choose windows long enough for healthy CFS samples to catch up, and
check that slow prints still meet the extrusion and deposition minimums.
Then replay low-flow and no-flow traces and verify detection latency and
episode behavior for each printer. The bundled numeric values are starting
points for those traces.
