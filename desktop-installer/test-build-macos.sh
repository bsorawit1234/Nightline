#!/bin/sh
set -eu

installer=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
scratch=$(mktemp -d "${TMPDIR:-/tmp}/nightline-macos-test.XXXXXX")
trap 'rm -rf "$scratch"' EXIT HUP INT TERM

expect_failure() {
    message=$1
    shift
    if "$@" >"$scratch/output" 2>&1; then
        cat "$scratch/output" >&2
        printf 'expected failure containing: %s\n' "$message" >&2
        exit 1
    fi
    if ! grep -Fq "$message" "$scratch/output"; then
        cat "$scratch/output" >&2
        printf 'missing expected error: %s\n' "$message" >&2
        exit 1
    fi
}

expect_failure 'Missing staged payload archive' env \
    NIGHTLINE_MACOS_MODE=beta \
    NIGHTLINE_MACOS_INPUTS="$scratch/missing" \
    sh "$installer/build-macos.sh" "$scratch/output"

expect_failure 'distribution mode requires NIGHTLINE_SIGNING_IDENTITY and NIGHTLINE_NOTARY_PROFILE' env \
    NIGHTLINE_MACOS_MODE=distribution \
    NIGHTLINE_SIGNING_IDENTITY= \
    NIGHTLINE_NOTARY_PROFILE= \
    NIGHTLINE_MACOS_INPUTS="$scratch/missing" \
    sh "$installer/build-macos.sh" "$scratch/output"

mkdir -p "$scratch/wrong-inputs/native"
printf 'not the pinned release archive\n' >"$scratch/wrong-inputs/iDriveDeck-v0.7.19-payloads.zip"
expect_failure 'payload archive SHA-256 mismatch' env \
    NIGHTLINE_MACOS_MODE=beta \
    NIGHTLINE_MACOS_INPUTS="$scratch/wrong-inputs" \
    sh "$installer/build-macos.sh" "$scratch/output"

printf 'macOS build preflight checks passed\n'
