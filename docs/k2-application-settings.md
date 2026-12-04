# k2-application-settings

Seeds the selected applications' settings for the detected printer model.
Existing settings files retain their contents, ownership, and permissions.

## Lifecycle

Firmware assembly enables this OpenRC one-shot after `k2-system` and
`k2-data-layout`. The job requests the factory model and checks every
selected default before writing files. It installs missing files atomically
and exits. An interrupted run can retry with the files it already installed.

## Build inputs and command line

Place `settings.json` in `/etc/k2-unlocked/defaults` with one entry for each
selected file. Source paths are relative to that directory. The service
expands `{model}` to `K2Plus` or `K2Pro`. Target paths are relative to
`/mnt/UDISK/.k2-unlocked/printer_data/config/printer`. The data layout
must provide the target parent directories.

```json
[
  {"source": "klipper/{model}.cfg", "target": "klipper/printer.cfg"},
  {"source": "moonraker/moonraker.conf", "target": "moonraker/moonraker.conf"}
]
```

Use `-defaults` and `-socket` to override the defaults directory and
system API socket. Use `-mount` and `-device` to identify the UDISK mount
and its block device. It uses the
`factory.model` request and exits nonzero if the model, defaults, or target
paths fail validation. The job exposes no listening socket.
