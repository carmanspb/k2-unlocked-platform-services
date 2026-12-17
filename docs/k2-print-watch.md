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
the service uses JPEG so the saved frame matches the model input and remains
viewable. The result URL points to Klipper's debris webhook through Moonraker.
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
latency without loading a model. The touchscreen uses K2 System to enable
debris identification:

```sh
curl -sS -X POST http://127.0.0.1:7125/server/extensions/request \
  -H 'Content-Type: application/json' \
  -d '{"agent":"k2-print-watch","method":"print_watch_camera_probe","arguments":{}}'
```

Send `{"version":1,"method":"print_watch.set","params":{"feature":"bed_debris","enabled":true}}`
to K2 System's `/run/k2-unlocked/system.sock` socket. The same request with
`enabled:false` stops an active check and unloads the model. Read the current
toggle state with `{"version":1,"method":"print_watch.get","params":{"feature":"bed_debris"}}`.
K2 System returns `{"result":{"feature":"bed_debris","available":true,"enabled":true}}`
when Print Watch responds. Print Watch returns the feature state; K2 System
relays it unchanged. If the agent cannot be reached, K2 System returns an
error and the UI should disable the toggle. For `feature:"failed_print"`,
Print Watch reports availability based on the installed model pair.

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

The touchscreen uses K2 System's local socket API:

| Method | Parameters | Result |
| --- | --- | --- |
| `print_watch.get` | `feature: "bed_debris"` | Live `feature`, `available`, and `enabled` from Print Watch; a transport error if the agent cannot be reached. |
| `print_watch.set` | `feature: "bed_debris"`, `enabled` (boolean) | Applied `feature`, `available`, and `enabled`, or an error if the agent cannot apply the change. |
| `print_watch.get` | `feature: "failed_print"` | Live availability and enabled state. Availability requires a configured result URL and installed `.param` and `.bin` model files. |
| `print_watch.set` | `feature: "failed_print"`, `enabled` (boolean) | Enables or disables failed-print monitoring while keeping the service running. Enabling without model files leaves it unavailable. |

`enabled` controls bed-debris identification; `failed_print_enabled` controls
failed-print identification. K2 System's `print_watch.set` changes the running
service and saves the requested value in the live config. If the config cannot
be saved, the API returns an error and keeps the previous switch value.
Disabling cancels an active check and unloads
its model. The touchscreen reads and changes the state through K2 System;
it does not contact Moonraker or Print Watch directly. Neither operation
changes the OpenRC service state.

Print Watch registers the configured `failed_print_start_method`,
`failed_print_layer_method`, and `failed_print_end_method` with Moonraker.
The defaults are `print_watch.print_start`, `print_watch.layer_start`, and
`print_watch.print_end`. When reading saved settings, the service maps the
previous defaults (`print_watch.print_started`, `print_watch.layer_started`,
and `print_watch.print_ended`) to these names in memory. Other custom names
remain unchanged. Upgrading or rolling back leaves the saved file intact.

Klipper sends print start after homing and heating and print end on completion
or cancellation. When detection is enabled, print start loads the model.
Until the first layer notification, the service captures a frame every
`failed_print_capture_interval_ms` (5 seconds by default), beginning one
interval after the monitor starts. Timed captures leave the layer count and
duration history unchanged. No slicer metadata or position tracking is required.

A layer-start notification replaces the timer schedule and triggers an
immediate capture. After a completed layer, the service retains up to four
recent durations and uses the shortest as its next estimate. If the estimate
is at least `failed_print_min_layer_ms`, it divides the estimated duration
into equal intervals as close as possible to `failed_print_capture_interval_ms`
(within 80–120% of that interval), excluding the predicted end. For example,
with 10 and 5 seconds, an estimate of 9 seconds schedules one capture at 0;
10 seconds schedules 0 and 5; 13 seconds schedules 0, 4.33, and 8.67.
The next layer event cancels the old schedule. If notifications stop, timed
captures resume one interval past the predicted end, at least
`failed_print_min_layer_ms` after the last layer start. For a first layer
with no duration history, this means 10 seconds after its start by default,
then every 5 seconds. There is no Moonraker polling.
Status and logs include the last completed layer duration, estimate, and
planned capture offsets for tuning.

If a score reaches `failed_print_threshold`, the service requests a second
camera frame immediately after inference. It sends one empty JSON notification
to `failed_print_result_url` only when the confirmation frame also crosses
the threshold. `failed_print_observe_only=true` records the detection without
notifying. By default, the service POSTs `{}` to
`/printer/print_watch/failed`. Klipper schedules its existing `PAUSE` command
and runs it only if the print is still active when the command executes. The
endpoint uses the same `{"result":{"accepted":true}}` response contract as
debris detection; acceptance does not guarantee that `PAUSE` ran. Print end or
feature disable unloads the model.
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
`print-*` directory during print-monitoring trials. Leave it empty to avoid
disk writes in normal operation. The same `capture_max_frames` bound applies.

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
