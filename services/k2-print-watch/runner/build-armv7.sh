#!/bin/sh
set -eu

: "${CROSS_BIN:?set CROSS_BIN to the Bootlin ARMv7 musl bin directory}"
: "${NCNN_SRC:?set NCNN_SRC to ncnn 20261020 source}"
: "${NCNN_BUILD:?set NCNN_BUILD to its ARMv7 NEON build directory}"
: "${JPEG_SRC:?set JPEG_SRC to libjpeg-turbo 3.2.0 source}"
: "${JPEG_BUILD:?set JPEG_BUILD to its ARMv7 NEON build directory}"
: "${OUTPUT:?set OUTPUT to the runner output path}"

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
"$CROSS_BIN/arm-linux-g++" -O3 -DNDEBUG -march=armv7-a -mfpu=neon \
    -mfloat-abi=hard -std=c++11 -static -s \
    -I"$NCNN_SRC/src" -I"$NCNN_BUILD/src" -I"$JPEG_SRC/src" -I"$JPEG_BUILD" \
    "$script_dir/ncnn_runner.cpp" "$NCNN_BUILD/src/libncnn.a" \
    "$JPEG_BUILD/libturbojpeg.a" -lpthread -lm -o "$OUTPUT"
