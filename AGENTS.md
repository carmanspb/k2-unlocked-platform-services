# K2 Unlocked Platform Services agent instructions

Platform Services is part of K2 Unlocked. Follow the
[main AGENTS.md](https://github.com/carmanspb/k2-unlocked/blob/main/AGENTS.md).
Prefer `../k2-unlocked/AGENTS.md` after verifying that the sibling's Git remote
identifies `carmanspb/k2-unlocked`. Use GitHub if the local file is unavailable.
Report when neither source is accessible.

## Platform Services rules

- Keep the Go startup and runtime services in `services/`, shared Go code in
  `internal/`, and OpenRC definitions in `openrc/`. Platform owns the Linux
  base and boot integration. K2 Unlocked owns distribution assembly.
- Verify that `origin` identifies `carmanspb/k2-unlocked-platform-services`.
  Base standalone changes and their PRs on `develop`. Use the dependency
  branch as the base for stacked work. Promote `develop` to `main` through
  a separate owner-reviewed PR.
- Check the [services overview](docs/services-overview.md) and the affected
  service docs before changing startup order, build selection, or runtime
  contracts. Preserve existing settings and printer data, and verify the
  writable UDISK mount before changing persistent paths.
- For Go or OpenRC changes, follow the [test guide](tests/README.md) and
  [CI workflow](.github/workflows/ci.yml). Use the Go version from `go.mod`,
  check Go formatting and OpenRC syntax, run `go vet ./...` and the race tests,
  and verify the Linux ARMv7 package when the change affects its contents.
- Use synthetic identity and temporary storage for host tests. Keep printer
  identifiers and credentials out of fixtures and logs. Get task-specific
  authorization for live printer checks and report those results separately
  from host checks.
