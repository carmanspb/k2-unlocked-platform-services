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

GitHub Actions cross-compiles the seven binaries with `CGO_ENABLED=0`,
`GOOS=linux`, `GOARCH=arm`, and `GOARM=7`. Download the
`k2-platform-services-linux-armv7` artifact from the workflow run. Verify
its archive with `sha256sum -c k2-platform-services-linux-armv7.tar.gz.sha256`
before importing the tree into a firmware image.

A printer boot is needed to verify display handoff, radio qualification,
factory reads on each board, and the OpenRC dependency chain. Test USB
formatting with a disposable drive.


USB mount host tests cover target-path safety, removable-volume selection,
filesystem policy, safe-eject suppression, event filtering and cancellation,
and a fresh-image UTC API fixture. They never mount or format physical drives.
A physical acceptance run must cover startup with a connected drive, insertion,
ejection without remount, reconnection, touchscreen browsing/import, and explicit
formatting followed by remounting. Select the matching Platform base and service
build before claiming this flow works on Alpine.

Run `sh tests/signed-packages.sh` from the repository root with OpenSSL,
Docker, ARMv7 execution support and a local ARMv7 `alpine:3.25` image.
The offline container uses a temporary signing key and real APK transactions
to check upgrades, new K2 packages, nested dependencies, exclusion of an
unrelated upgrade and rejection of a damaged index.
