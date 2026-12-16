#!/bin/sh
set -eu

output=${1:?pass the output runner path}
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

# Local builders may supply the same pinned toolchain and libraries directly.
if [ -z "${CROSS_BIN:-}" ] || [ -z "${NCNN_SRC:-}" ] || [ -z "${NCNN_BUILD:-}" ] ||
   [ -z "${JPEG_SRC:-}" ] || [ -z "${JPEG_BUILD:-}" ]; then
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT HUP INT TERM
    toolchain=armv7-eabihf--musl--stable-2024.05-1
    toolchain_url="https://toolchains.bootlin.com/downloads/releases/toolchains/armv7-eabihf/tarballs/$toolchain.tar.xz"
    jpeg_url="https://github.com/libjpeg-turbo/libjpeg-turbo/releases/download/3.2.0/libjpeg-turbo-3.2.0.tar.gz"
    curl -fL --retry 3 -o "$work/toolchain.tar.xz" "$toolchain_url"
    echo "5b34157a4c9f53064002f12f57c42836cd551c591a4be6a99b3ee201add506aa  $work/toolchain.tar.xz" | sha256sum -c -
    tar -xJf "$work/toolchain.tar.xz" -C "$work"
    "$work/$toolchain/relocate-sdk.sh"
    CROSS_BIN="$work/$toolchain/bin"

    git clone --quiet --depth 1 --branch 20261020 https://github.com/Tencent/ncnn.git "$work/ncnn"
    test "$(git -C "$work/ncnn" rev-parse HEAD)" = 7e36d25cb153092ba87a60530455c7376fedf452
    NCNN_SRC="$work/ncnn"
    NCNN_BUILD="$work/ncnn-build"
    cmake -S "$NCNN_SRC" -B "$NCNN_BUILD" -DCMAKE_BUILD_TYPE=Release \
        -DCMAKE_SYSTEM_NAME=Linux -DCMAKE_SYSTEM_PROCESSOR=armv7 \
        -DCMAKE_C_COMPILER="$CROSS_BIN/arm-linux-gcc" \
        -DCMAKE_CXX_COMPILER="$CROSS_BIN/arm-linux-g++" \
        -DCMAKE_CXX_FLAGS='-march=armv7-a -mfpu=neon -mfloat-abi=hard' \
        -DNCNN_VULKAN=OFF -DNCNN_OPENMP=OFF -DNCNN_SHARED_LIB=OFF \
        -DNCNN_BUILD_TOOLS=OFF -DNCNN_BUILD_TESTS=OFF -DNCNN_BUILD_EXAMPLES=OFF \
        -DNCNN_BUILD_BENCHMARK=OFF
    cmake --build "$NCNN_BUILD" --parallel 2

    curl -fL --retry 3 -o "$work/libjpeg-turbo.tar.gz" "$jpeg_url"
    echo "6f30092cef9fb839779646608f4ee14ae3cbac989c47fa05e841b0841f09878e  $work/libjpeg-turbo.tar.gz" | sha256sum -c -
    tar -xzf "$work/libjpeg-turbo.tar.gz" -C "$work"
    JPEG_SRC="$work/libjpeg-turbo-3.2.0"
    JPEG_BUILD="$work/jpeg-build"
    cmake -S "$JPEG_SRC" -B "$JPEG_BUILD" -DCMAKE_BUILD_TYPE=Release \
        -DCMAKE_SYSTEM_NAME=Linux -DCMAKE_SYSTEM_PROCESSOR=armv7 \
        -DCMAKE_C_COMPILER="$CROSS_BIN/arm-linux-gcc" \
        -DCMAKE_CXX_COMPILER="$CROSS_BIN/arm-linux-g++" \
        -DENABLE_SHARED=OFF -DENABLE_STATIC=ON -DWITH_SIMD=ON
    cmake --build "$JPEG_BUILD" --target turbojpeg-static --parallel 2
fi

export CROSS_BIN NCNN_SRC NCNN_BUILD JPEG_SRC JPEG_BUILD
OUTPUT=$output "$script_dir/build-armv7.sh"
