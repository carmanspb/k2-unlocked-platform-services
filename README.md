<p align="center">
  <img src="https://raw.githubusercontent.com/carmanspb/k2-unlocked/main/assets/banner.png" alt="K2 Unlocked" width="830">
</p>

<p align="center">
  <a href="https://github.com/carmanspb/k2-unlocked-platform-services/releases/latest"><img alt="Platform Services stable release" src="https://img.shields.io/github/v/release/carmanspb/k2-unlocked-platform-services?filter=%21%2A-%2A&amp;label=Stable&amp;color=238636"></a>
  &ensp;
  <a href="LICENSE"><img alt="License GPL-3.0" src="https://img.shields.io/badge/License-GPL--3.0-0969DA?style=flat"></a>
  &ensp;
  <a href="https://github.com/sponsors/carmanspb"><img alt="Sponsor on GitHub" src="https://img.shields.io/badge/Sponsor%20Me!-white?style=social&amp;logo=github"></a>
  &ensp;
  <a href="https://ko-fi.com/k2unlocked"><img alt="Support K2 Unlocked on Ko-fi" src="https://img.shields.io/badge/Ko--fi-white?logo=kofi&amp;logoColor=F16061&amp;style=social"></a>
</p>

<h4 align="center">
  <a href="https://k2unlocked.org/install.html"><strong>Get K2 Unlocked</strong></a> &middot;
  <a href="https://k2unlocked.org/features/platform-services/index.html">System services</a> &middot;
  <a href="https://k2unlocked.org/features/performance-comparisons/index.html">Performance</a> &middot;
  <a href="https://k2unlocked.org/want-to-help.html">Contributing</a>
</h4>

### K2 Unlocked Platform Services

Platform Services contains the Go services and OpenRC service definitions that start and run alongside
[K2 Unlocked firmware](https://github.com/carmanspb/k2-unlocked). They prepare
storage, networking, and application settings, and support features such as
[Print Watch](https://k2unlocked.org/features/print-watch/index.html) and
[software updates](https://k2unlocked.org/updates.html).

The [Hardware Bus service](docs/k2-hardware-bus.md) defines startup, the
deployed recovery policy, and coordinated service actions for the separate
[native Hardware Bus component](https://github.com/carmanspb/k2-unlocked-hardware-bus).
Its service package is versioned separately from the native executable and
Klipper client.

For the owner overview, see [System services](https://k2unlocked.org/features/platform-services/index.html)
or its [Markdown source](https://github.com/carmanspb/k2-unlocked/blob/main/site/content/features/01-platform-services/overview.md).

For development, see the [services overview](docs/services-overview.md)
and the [shared release pipeline](https://github.com/carmanspb/k2-unlocked/blob/develop/docs/release-orchestration/package-releases.md).
[K2 Unlocked Platform](https://github.com/carmanspb/k2-unlocked-platform)
provides the kernel, Linux base, and boot integration. The
[K2 Unlocked distribution repository](https://github.com/carmanspb/k2-unlocked)
selects the services and assembles the installable firmware.

### Affiliation

K2 Unlocked Platform Services is part of K2 Unlocked, an independent open-source project for Creality K2 printers.
Creality has no affiliation with K2 Unlocked and does not endorse it.
K2 Unlocked does not bundle proprietary Creality code, scripts, or binaries.
The printer's controllers and MCUs continue to run the Creality firmware already installed on them.
