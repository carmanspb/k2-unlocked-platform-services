# Platform services tests

Run the service tests from the repository root with Go 1.25 or newer.

```sh
go vet ./...
go test -race -coverpkg=./... -coverprofile=coverage.out ./...
go tool cover -func=coverage.out
```

Use `go test ./services/k2-system` to run only the system API tests. The
suite uses synthetic factory records, a local Unix socket, and temporary
directories. It does not access a printer or format actual drives.

GitHub Actions cross-compiles the six binaries with `CGO_ENABLED=0`,
`GOOS=linux`, `GOARCH=arm`, and `GOARM=7`. Download the
`k2-platform-services-linux-armv7` artifact from the workflow run. Verify
its archive with `sha256sum -c k2-platform-services-linux-armv7.tar.gz.sha256`
before importing the tree into a firmware image.

A printer boot is needed to verify display handoff, radio qualification,
factory reads on each board, and the OpenRC dependency chain. Test USB
formatting with a disposable drive.

## Publish a release

To publish a release from GitHub without using Git commands:

1. Open [Release Platform Services](https://github.com/carmanspb/k2-unlocked-platform-services/actions/workflows/release.yml).
2. Click **Run workflow** and select `main` as the branch.
3. Enter a new version such as `v0.1.0` or `v0.1.0-beta.1` in the version field.
4. Click **Run workflow**. After the checks pass, the workflow creates the
   tag at the commit it built and publishes the release. Versions with a
   prerelease suffix are marked as prereleases on GitHub.

Alternatively, create and push a `vMAJOR.MINOR.PATCH` or
`vMAJOR.MINOR.PATCH-PRERELEASE` tag on an approved
commit from `main`. For example:

```sh
git tag -a v0.1.0 -m 'Platform Services v0.1.0'
git push origin v0.1.0
```

The [release workflow](../.github/workflows/release.yml) runs the same tests
and ARMv7 package build as CI. After CI passes, the workflow verifies the
checksum and publishes a GitHub release with generated release notes and
these assets:

- `k2-platform-services-linux-armv7.tar.gz`
- `k2-platform-services-linux-armv7.tar.gz.sha256`

Confirm that both assets appear on the [releases page](https://github.com/carmanspb/k2-unlocked-platform-services/releases).
Download both files to the same directory and verify the archive with
`sha256sum -c k2-platform-services-linux-armv7.tar.gz.sha256` before use.
