<h1 align="center"> K2 Unlocked • Platform Services </h1>

K2 Unlocked Platform Services provides the Go services that prepare a Creality
K2 printer at boot and expose local system controls while it runs. The services
run under OpenRC.

[K2 Unlocked Platform](https://github.com/carmanspb/k2-unlocked-platform)
provides the custom kernel, Linux base, and boot integration. The
[K2 Unlocked repository](https://github.com/carmanspb/k2-unlocked)
selects services for each build, supplies application defaults, and assembles
the installable firmware.

Use the [services overview](docs/services-overview.md) to see which services
each build enables and in what order. Each service page describes its inputs,
configuration, and local interfaces.

## Affiliation

K2 Unlocked Platform Services is part of K2 Unlocked, an independent open-source project for Creality K2 printers.
Creality has no affiliation with K2 Unlocked and does not endorse it.
K2 Unlocked does not bundle proprietary Creality code, scripts, or binaries.
The printer's controllers and MCUs continue to run the Creality firmware already installed on them.
