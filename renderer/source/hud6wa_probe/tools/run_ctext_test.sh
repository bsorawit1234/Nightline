#!/usr/bin/env bash
# Host build+run of the cText wire-byte test (no car, no QNX needed).
set -eu
cd "$(dirname "$0")/.."
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
clang -O1 -c tools/test_ctext.c -o "$T/test.o"
clang -O1 -c rgi_render.c -o "$T/rgi_render.o"
clang -O1 -c rgi_mem.c -o "$T/rgi_mem.o"
clang++ -O1 -w -std=c++17 -fno-exceptions -fno-rtti -c rgi_shape.cpp -o "$T/rgi_shape.o"
clang++ "$T/test.o" "$T/rgi_render.o" "$T/rgi_mem.o" "$T/rgi_shape.o" -o "$T/test_ctext"
"$T/test_ctext"
