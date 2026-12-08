#!/usr/bin/env python3
"""Build a link-only import stub libc for the freestanding ARM renderer.

The car's libc.so.3 export is stripped, so instead of mirroring its dynsym
this stub simply defines the symbols listed in --symbols-file as dummy
functions and carries the soname libc.so.3; at run time the QNX loader binds
the same names to the real libc. build-thai.sh cross-checks the symbol list
against the imports of the upstream release binary, which is known to load
and run on the head unit.

Usage: make_importlib.py --symbols-file NAMES --out DIR
"""
import subprocess
import sys
import tempfile
from pathlib import Path


def main() -> int:
    args = dict(zip(sys.argv[1::2], sys.argv[2::2]))
    wanted = [line.strip() for line in Path(args["--symbols-file"]).read_text().splitlines() if line.strip()]
    out = Path(args["--out"])
    out.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as tmp:
        asm = Path(tmp) / "stubs.s"
        lines = [".text"]
        for name in wanted:
            lines += [f".globl {name}", f".type {name},%function", f"{name}:", "    bx lr"]
        asm.write_text("\n".join(lines) + "\n")
        obj = Path(tmp) / "stubs.o"
        subprocess.run(["clang", "--target=armv7-unknown-none-eabi", "-march=armv7-a",
                        "-mfloat-abi=softfp", "-mfpu=vfpv3-d16", "-c", str(asm), "-o", str(obj)],
                       check=True)
        subprocess.run(["arm-none-eabi-ld", "-shared", "-soname", "libc.so.3",
                        "--build-id=none", "-o", str(out / "libc.so.3"), str(obj)], check=True)
    print(f"make_importlib: {out / 'libc.so.3'} ({len(wanted)} symbols)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
