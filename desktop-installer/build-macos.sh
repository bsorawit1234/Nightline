#!/bin/sh
set -eu

installer=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
repo=$(CDPATH= cd -- "$installer/.." && pwd -P)
inputs=${NIGHTLINE_MACOS_INPUTS:-$HOME/Nightline-macos-inputs}
archive=$inputs/iDriveDeck-v0.7.19-payloads.zip
fileops=$inputs/native/fileops.c
mode=${NIGHTLINE_MACOS_MODE:-beta}
version=0.7.20
build=45
bundle_id=com.nightline.desktop-installer
archive_sha=0dae7ad39c45c6696cde61d08aaeebdb33e3f6d1f94453255905b8cf75984289
fileops_sha=2e3eddb58765dbc73491674f92e11253ec19f0a27d828fabe4f3d42fe5b420bd

fail() {
    printf 'build-macos.sh: %s\n' "$*" >&2
    exit 1
}

if [ "$#" -ne 1 ]; then
    fail "usage: NIGHTLINE_MACOS_INPUTS=/path/to/inputs $0 <output-directory>"
fi
case "$mode" in
    beta|distribution) ;;
    *) fail "NIGHTLINE_MACOS_MODE must be beta or distribution" ;;
esac

if [ "$mode" = distribution ]; then
    if [ -z "${NIGHTLINE_SIGNING_IDENTITY:-}" ] || [ -z "${NIGHTLINE_NOTARY_PROFILE:-}" ]; then
        fail "distribution mode requires NIGHTLINE_SIGNING_IDENTITY and NIGHTLINE_NOTARY_PROFILE"
    fi
    case "$NIGHTLINE_SIGNING_IDENTITY" in
        "Developer ID Application:"*) ;;
        *) fail "NIGHTLINE_SIGNING_IDENTITY must name a Developer ID Application certificate" ;;
    esac
    identities=$(security find-identity -v -p codesigning 2>&1) || fail "could not inspect code-signing identities: $identities"
    printf '%s\n' "$identities" | grep -Fq -- "$NIGHTLINE_SIGNING_IDENTITY" || \
        fail "Developer ID identity is not available in the Keychain: $NIGHTLINE_SIGNING_IDENTITY"
    command -v xcodebuild >/dev/null 2>&1 || fail "Xcode 14 or later is required for notarization"
    xcode_major=$(xcodebuild -version 2>/dev/null | awk '$1 == "Xcode" { split($2, version, "."); print version[1] }')
    case "$xcode_major" in
        ''|*[!0-9]*) fail "could not determine the active Xcode version" ;;
    esac
    [ "$xcode_major" -ge 14 ] || fail "Xcode 14 or later is required for notarization"
    xcrun --find notarytool >/dev/null 2>&1 || fail "xcrun notarytool is required for distribution mode"
    xcrun --find stapler >/dev/null 2>&1 || fail "xcrun stapler is required for distribution mode"
fi

if [ ! -f "$archive" ]; then
    fail "Missing staged payload archive: $archive. Download iDriveDeck-v0.7.19-payloads.zip from the documented release URL."
fi
archive_actual=$(shasum -a 256 "$archive" | awk '{print $1}')
[ "$archive_actual" = "$archive_sha" ] || \
    fail "payload archive SHA-256 mismatch: expected $archive_sha, got $archive_actual"
if [ ! -f "$fileops" ]; then
    fail "Missing upstream fileops fixture: $fileops. Use source/native/fileops.c from the pinned iDriveDeck baseline."
fi
fileops_actual=$(shasum -a 256 "$fileops" | awk '{print $1}')
[ "$fileops_actual" = "$fileops_sha" ] || \
    fail "upstream fileops fixture SHA-256 mismatch: expected $fileops_sha, got $fileops_actual"
unzip -tq "$archive" || fail "payload archive is not a valid ZIP: $archive"

for tool in go python3 shasum unzip lipo hdiutil codesign plutil ditto; do
    command -v "$tool" >/dev/null 2>&1 || fail "required macOS build tool is missing: $tool"
done
[ -f "$installer/Installer-Quick-Start.md" ] || fail "bundled Quick Start is missing"
[ -f "$installer/../LICENSE" ] || fail "root license is missing"
[ -d "$installer/Licenses" ] || fail "installer license notices are missing"

mkdir -p "$1"
out=$(CDPATH= cd -- "$1" && pwd -P)
case "$out" in
    "$repo"|"$repo"/*) fail "output directory must be outside the source worktree: $out" ;;
esac

work=$(mktemp -d "${TMPDIR:-/tmp}/nightline-macos-build.XXXXXX")
mounted=0
app_pid=
cleanup() {
    if [ "$mounted" -eq 1 ]; then
        hdiutil detach "$work/mount" >/dev/null 2>&1 || true
    fi
    if [ -n "$app_pid" ]; then
        kill "$app_pid" 2>/dev/null || true
    fi
    rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
mkdir -p "$work/upstream" "$work/source" "$work/package" "$work/dmg" "$work/mount" "$work/installed"

python3 - "$archive" "$work/upstream" <<'PY'
from pathlib import PurePosixPath
import stat
import sys
from zipfile import ZipFile

archive = sys.argv[1]
with ZipFile(archive) as package:
    names = set()
    for entry in package.infolist():
        path = PurePosixPath(entry.filename)
        mode = entry.external_attr >> 16
        if path.is_absolute() or ".." in path.parts or "\\" in entry.filename or stat.S_ISLNK(mode):
            raise SystemExit(f"unsafe path in pinned payload archive: {entry.filename}")
        if not path.parts or path.parts[0] not in {"payload", "installer-profiles.json"}:
            raise SystemExit(f"unexpected top-level path in pinned payload archive: {entry.filename}")
        names.add(entry.filename.rstrip("/"))
    required = {
        "installer-profiles.json",
        "payload/BoostDeck/BoostDeck.xml",
        "payload/ID6FullShiftDeck/ID6FullShiftDeck.xml",
        "payload/entrynav/profiles.json",
        "payload/entrynav/shiftdeck-0.1.2-armhf.tar",
        "payload/tools/gaugedeck-fileops",
    }
    missing = sorted(required - names)
    if missing:
        raise SystemExit("pinned payload archive is missing required assets: " + ", ".join(missing))
PY
unzip -q "$archive" -d "$work/upstream"

cp -R "$installer/." "$work/source/"
cp -R "$work/upstream/payload" "$work/source/payload"
cp "$work/upstream/installer-profiles.json" "$work/source/installer-profiles.json"
mkdir -p "$work/source/native"
cp "$fileops" "$work/source/native/fileops.c"

cd "$work/source"
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o "$work/package/Nightline-arm64" .
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -o "$work/package/Nightline-x86_64" .

bundle="$work/package/Nightline.app"
ditto "$installer/template/mac/ID6Apps Installer.app" "$bundle"
mkdir -p "$bundle/Contents/MacOS"
lipo -create "$work/package/Nightline-x86_64" "$work/package/Nightline-arm64" -output "$bundle/Contents/MacOS/NightlineInstaller"
plist="$bundle/Contents/Info.plist"
plutil -replace CFBundleName -string Nightline "$plist"
plutil -replace CFBundleDisplayName -string Nightline "$plist"
plutil -replace CFBundleIdentifier -string "$bundle_id" "$plist"
plutil -replace CFBundleExecutable -string NightlineInstaller "$plist"
plutil -replace CFBundleShortVersionString -string "$version" "$plist"
plutil -replace CFBundleVersion -string "$build" "$plist"
[ "$(plutil -extract LSMinimumSystemVersion raw -o - "$plist")" = 13.0 ] || \
    fail "application template must keep macOS 13 as its minimum"

if [ "$mode" = distribution ]; then
    codesign --force --sign "$NIGHTLINE_SIGNING_IDENTITY" --options runtime --timestamp "$bundle"
    dmg_name="Nightline-$version-macOS.dmg"
else
    codesign --force --sign - "$bundle"
    dmg_name="Nightline-$version-macOS-beta.dmg"
fi
codesign --verify --strict --verbose=2 "$bundle"
for arch in arm64 x86_64; do
    lipo -archs "$bundle/Contents/MacOS/NightlineInstaller" | tr ' ' '\n' | grep -qx "$arch" || \
        fail "universal application is missing the $arch architecture"
done

ditto "$bundle" "$work/dmg/Nightline.app"
ln -s /Applications "$work/dmg/Applications"
cp "$installer/Installer-Quick-Start.md" "$work/dmg/Quick Start.md"
cp "$repo/LICENSE" "$work/dmg/LICENSE"
cp -R "$installer/Licenses" "$work/dmg/Licenses"
dmg="$work/package/$dmg_name"
hdiutil create -quiet -volname Nightline -srcfolder "$work/dmg" -ov -format UDZO "$dmg"

if [ "$mode" = distribution ]; then
    codesign --force --sign "$NIGHTLINE_SIGNING_IDENTITY" --timestamp --identifier "$bundle_id.dmg" "$dmg"
    codesign --verify --strict --verbose=2 "$dmg"
    notary_result="$work/notary-result.json"
    if ! xcrun notarytool submit "$dmg" --keychain-profile "$NIGHTLINE_NOTARY_PROFILE" \
        --wait --output-format json >"$notary_result"; then
        cat "$notary_result" >&2
        fail "Apple notarization submission failed"
    fi
    if ! python3 - "$notary_result" <<'PY'
import json
import sys
with open(sys.argv[1], encoding="utf-8") as result:
    status = json.load(result).get("status")
if status != "Accepted":
    raise SystemExit(f"Apple notarization was not accepted: {status or 'unknown status'}")
PY
    then
        cat "$notary_result" >&2
        fail "Apple did not accept the notarization request"
    fi
    xcrun stapler staple "$dmg" || fail "could not staple Apple's notarization ticket"
    xcrun stapler validate "$dmg" || fail "stapled notarization ticket did not validate"
fi

hdiutil verify "$dmg"
hdiutil attach -readonly -nobrowse -mountpoint "$work/mount" "$dmg" >/dev/null
mounted=1
if [ ! -d "$work/mount/Nightline.app" ] || [ ! -L "$work/mount/Applications" ] || \
    [ ! -f "$work/mount/Quick Start.md" ] || [ ! -f "$work/mount/LICENSE" ] || \
    [ ! -f "$work/mount/Licenses/LICENSE-EntryNav-Apps" ] || \
    [ ! -f "$work/mount/Licenses/NBT-AAD-LICENSE.md" ]; then
    fail "DMG is missing the app, Applications link, Quick Start, or license notices"
fi
codesign --verify --strict --verbose=2 "$work/mount/Nightline.app"
ditto "$work/mount/Nightline.app" "$work/installed/Nightline.app"
hdiutil detach "$work/mount" >/dev/null
mounted=0

"$work/installed/Nightline.app/Contents/MacOS/NightlineInstaller" -no-browser >"$work/app.log" 2>&1 &
app_pid=$!
app_url=
attempt=0
while [ "$attempt" -lt 40 ]; do
    if [ -s "$work/app.log" ]; then
        app_url=$(sed -n '1p' "$work/app.log")
        case "$app_url" in http://127.0.0.1:*) break ;; esac
    fi
    kill -0 "$app_pid" 2>/dev/null || { cat "$work/app.log" >&2; fail "installed app exited before serving the local UI"; }
    attempt=$((attempt + 1))
    sleep 0.25
done
case "$app_url" in http://127.0.0.1:*) ;; *) cat "$work/app.log" >&2; fail "installed app did not report its local UI URL" ;; esac
curl -fsS "$app_url" -o "$work/ui.html" || fail "installed app did not respond to a local UI request"
grep -Fq 'Nightline' "$work/ui.html" || fail "local UI response did not contain the Nightline page"
kill "$app_pid" 2>/dev/null || true
wait "$app_pid" 2>/dev/null || true
app_pid=

if [ -e "$out/$dmg_name" ] || [ -e "$out/$dmg_name.sha256" ]; then
    fail "artifact already exists in $out; move or remove it before rebuilding"
fi
(cd "$work/package" && shasum -a 256 "$dmg_name" >"$dmg_name.sha256")
(cd "$work/package" && shasum -a 256 -c "$dmg_name.sha256")
cp "$dmg" "$out/$dmg_name.tmp"
cp "$dmg.sha256" "$out/$dmg_name.sha256.tmp"
mv "$out/$dmg_name.tmp" "$out/$dmg_name"
mv "$out/$dmg_name.sha256.tmp" "$out/$dmg_name.sha256"
printf 'Created %s\n' "$out/$dmg_name"
printf 'Checksum %s\n' "$out/$dmg_name.sha256"
