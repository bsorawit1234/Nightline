#!/usr/bin/env bash
# Offline cross-build of the Thai-edition hud6wa_probe without the original
# analysis repo: needs clang, arm-none-eabi binutils and a libc.so.3 pulled
# from a head unit (CAR_LIBC, default: the 2026-11-09 car collection export).
# Same pipeline and checks as build.sh, plus -DLOG_STREET_TEXT so the on-car
# render log shows the exact SetText wire bytes for street texts.
set -eu
cd "$(dirname "$0")"
fail() { echo "CHECK FAIL: $*"; exit 7; }
HERE="$(pwd)"
OUT=build-thai; rm -rf "$OUT"; mkdir -p "$OUT"
[ -e ../../third_party ] || ln -s source/third_party ../../third_party   # rgi_shape.cpp include path
UNDEF="_exit _init_libc alarm calloc clock_gettime close dlerror dlopen dlsym nanosleep open pthread_create pthread_mutex_init pthread_mutex_lock pthread_mutex_unlock read signal write"
CFLAGS=(--target=armv7-unknown-none-eabi -march=armv7-a -mfloat-abi=softfp -mfpu=vfpv3-d16
        -mno-unaligned-access -nostdlib -ffreestanding -fno-builtin -fno-exceptions -Os -fno-ident -Wall -Werror)
clang "${CFLAGS[@]}" -DLOG_STREET_TEXT -c hud6wa_probe.c -o "$OUT/hud6wa_probe.o"
clang "${CFLAGS[@]}" -c rgi_render.c -o "$OUT/rgi_render.o"
clang "${CFLAGS[@]}" -c rgi_mem.c -o "$OUT/rgi_mem.o"
clang++ "${CFLAGS[@]/-Werror/}" -w -std=c++17 -fno-exceptions -fno-rtti -fno-threadsafe-statics -fno-use-cxa-atexit \
    -c rgi_shape.cpp -o "$OUT/rgi_shape.o"
clang "${CFLAGS[@]}" -c tools/m1_1_start.S -o "$OUT/start.o"
printf '%s\n' $UNDEF > "$OUT/libc_needed.txt"
# Cross-check the import list against the upstream release binary: it loads and
# runs on the head unit, so its imports are exactly what the car's libc exports.
UPSTREAM=/Users/boom/Downloads/bmw-carplay-cluster-navigation-main/bin/hud6wa_probe
if [ -f "$UPSTREAM" ]; then
    u=$(arm-none-eabi-nm -u "$UPSTREAM" | awk '{print $2}' | sort | tr '\n' ' ')
    [ "$u" = "$(printf '%s\n' $UNDEF | sort | tr '\n' ' ')" ] || fail "import list differs from the upstream binary: [$u]"
fi
python3 tools/make_importlib.py --symbols-file "$OUT/libc_needed.txt" --out "$OUT/importlib"
arm-none-eabi-ld -o "$OUT/hud6wa_probe" --dynamic-linker=/usr/lib/ldqnx.so.2 -e _start -Ttext-segment=0x100000 \
  -z now -z noexecstack -z max-page-size=0x1000 --build-id=none --no-allow-shlib-undefined \
  -L"$OUT/importlib" "$OUT/start.o" "$OUT/hud6wa_probe.o" "$OUT/rgi_render.o" "$OUT/rgi_shape.o" "$OUT/rgi_mem.o" -l:libc.so.3
H="$OUT/hud6wa_probe"
arm-none-eabi-readelf -hW "$H" | grep -q "Type:.*EXEC"                    || fail "not ET_EXEC"
arm-none-eabi-readelf -lW "$H" | grep -q "/usr/lib/ldqnx.so.2"            || fail "INTERP"
[ "$(arm-none-eabi-readelf -dW "$H" | grep NEEDED | sed 's/.*\[\(.*\)\]/\1/')" = "libc.so.3" ] || fail "NEEDED != libc.so.3"
arm-none-eabi-readelf -dW "$H" | grep -qE '\((INIT|FINI)(_ARRAY)?\)'     && fail "DT_INIT/FINI present"
arm-none-eabi-readelf -SW "$H" | grep -qE 'init_array|fini_array|tbss|tdata' && fail "init/fini/TLS section"
arm-none-eabi-readelf -lW "$H" | grep LOAD | grep -q RWE                 && fail "RWX segment"
got=$(arm-none-eabi-nm -u "$H" | awk '{print $2}' | sort | tr '\n' ' ')
exp=$(printf '%s\n' $UNDEF | sort | tr '\n' ' ')
[ "$got" = "$exp" ] || fail "imports [$got] != [$exp]"
DIS=$(arm-none-eabi-objdump -d "$H")
echo "$DIS" | grep -qE 'bl\s.*<(exit|dlclose)@plt>'                       && fail "exit/dlclose call"
echo "$DIS" | awk '/<_start>:/{f=1} f&&/bl.*<main>/{getline; print; exit}' | grep -q '_exit@plt' || fail "_start must _exit"
echo "OK $H sha256=$(shasum -a 256 "$H" | cut -f1 -d' ') size=$(wc -c < "$H")  (NOT EXECUTED)"
