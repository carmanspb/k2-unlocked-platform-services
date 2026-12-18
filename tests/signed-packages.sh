#!/bin/sh
# Run from the repository root. Only the disposable ARM container runs apk.
set -eu
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/keys"
openssl genrsa -out "$work/test-key" 2048
openssl rsa -in "$work/test-key" -pubout -out "$work/keys/k2-unlocked.rsa.pub"
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go test -tags apkcontainer -c \
    -o "$work/package-test" ./services/k2-system
docker run --rm -i --network none --platform linux/arm/v7 --pull never \
    -v "$work:/test:ro" alpine:3.25 sh -es <<'CONTAINER'
mkdir /testfeed /payload
package() {
    name="$1"
    version="$2"
    shift 2
    file="/testfeed/$name-$version.apk"
    apk mkpkg --info "name:$name" --info "version:$version" --info arch:armv7 \
        --files /payload --output "$file" "$@"
    apk --allow-untrusted adbsign --reset-signatures --sign-key /test/test-key "$file"
}
index() {
    apk --keys-dir /test/keys mkndx --sign-key /test/test-key -o /testfeed/Packages.adb /testfeed/*.apk
}
package unrelated 1-r0
package k2-system 1-r0
index
apk --no-network --repositories-file /dev/null --keys-dir /test/keys \
    --repository /testfeed/Packages.adb add k2-system unrelated
rm /testfeed/*.apk
package k2-system 2-r0 --info depends:libdemo
package libdemo 1-r0 --info depends:libnested
package libnested 1-r0
package unrelated 2-r0
for i in 1 2 3 4 5 6 7 8 9 10; do
    package "k2-new-$i" 1-r0
done
index
K2_TEST_CONTAINER=1 /test/package-test -test.v -test.run '^TestDisposableSignedContainer$'
apk --repositories-file /dev/null --no-network list --installed --manifest > /tmp/result
grep -qx 'unrelated 1-r0' /tmp/result
grep -qx 'k2-system 2-r0' /tmp/result
grep -qx 'libdemo 1-r0' /tmp/result
grep -qx 'libnested 1-r0' /tmp/result
test "$(grep -c '^k2-new-.* 1-r0$' /tmp/result)" = 10
CONTAINER
