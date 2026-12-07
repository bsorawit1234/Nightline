# Build the Nightline macOS installer

Use Go 1.27.3 or newer, Python 3, and the macOS command-line tools. Distribution
notarization also requires Xcode 14 or later. Stage the following inputs outside
Git, in `~/Nightline-macos-inputs/`:

- `iDriveDeck-v0.7.19-payloads.zip` from the
  [installer-v0.7.19 release](https://github.com/inotbarnacle/iDriveDeck/releases/tag/installer-v0.7.19),
  SHA-256 `0dae7ad39c45c6696cde61d08aaeebdb33e3f6d1f94453255905b8cf75984289`.
- `native/fileops.c` from iDriveDeck baseline
  `9ded3910ca77d628ebe381e95cbb7adb0c78738d`, SHA-256
  `2e3eddb58765dbc73491674f92e11253ec19f0a27d828fabe4f3d42fe5b420bd`.

The ZIP contains the staged standard, full-screen, and EntryNav2 payloads plus
their matching `installer-profiles.json`. The build command verifies both
inputs, extracts them safely into a temporary source copy, and leaves the
worktree's ignored staging paths untouched.

```sh
cd desktop-installer
./build-macos.sh /absolute/path/to/output
```

The default is a local beta: it builds a universal Apple silicon and Intel app,
ad hoc signs the app, creates `Nightline-0.7.20-macOS-beta.dmg`, mounts and
checks the image, smoke-tests the copied app's local UI, and writes a SHA-256
sidecar. The beta is not notarized and is for local testing; do not distribute
it. macOS may block a downloaded copy through Gatekeeper.

For a reviewed distribution build, supply an existing Developer ID Application
identity and `notarytool` Keychain profile:

```sh
NIGHTLINE_MACOS_MODE=distribution \
NIGHTLINE_SIGNING_IDENTITY='Developer ID Application: Name (TEAMID)' \
NIGHTLINE_NOTARY_PROFILE='nightline-notary' \
./build-macos.sh /absolute/path/to/output
```

Distribution mode enables Hardened Runtime and secure timestamps, signs the app
and DMG, submits to Apple, staples and validates the accepted ticket, then
checksums the final DMG. Missing or rejected signing and notarization inputs stop
the build. The script never stores credentials. See Apple's [packaging guide](https://developer.apple.com/documentation/xcode/packaging-mac-software-for-distribution)
and [notarization guide](https://developer.apple.com/documentation/security/notarizing-macos-software-before-distribution).

The release archive is the unmodified iDriveDeck v0.7.19 payload; it does not
include the separate ShiftDeck metric-default source patch in this repository.
The relevant NBT Evo and EntryNav2 binaries require a QNX/ARM rebuild to carry
that change. Fresh installs from this beta must not be advertised as defaulting
to km/h.

## Existing cross-platform build workflow

Use Go 1.27.3 or newer, Python 3 with Pillow, and the macOS command-line tools.
Build the QNX programs using [the native build guide](../../docs/BUILD.md), or
extract `tools/gaugedeck-fileops` from the matching release QNX archive. The
package ZIPs in the repository's `packages/` are the source for the embedded
payload and display variants.

Run these commands from this directory, substituting the helper and output paths.

```sh
python3 stage-payload.py ../../.. /absolute/path/to/gaugedeck-fileops
sh build-release.sh template /absolute/path/to/output
```

The release script runs the Go tests, makes an ad-hoc signed universal macOS
application and builds the two Windows executables. CarPlay Advanced is fetched
from st1ng's pinned GitHub release on request.

# CarPlay Navigation → 6WA Cluster

One extra option under **CarPlay** installs the third-party *Cluster Navigation*
(`carplay-6wa`) package so a wireless Google Maps or Apple Maps route shows its
next turn, street and distance on a supported **6WA** instrument cluster.

## Release provenance

Nightline **ships the reviewed Cluster Navigation release built in**
(`cluster6wa/release.zip`, embedded in the binary). This personal,
non-commercial build keeps the upstream PolyForm Noncommercial license files
intact inside the archive. On first use the installer verifies the ZIP against
the pinned SHA-256 `ba750b9c…4a3ed9`, its own `SHA256SUMS` manifest, and
`bin/SIZES`; missing files, altered payloads, unsafe paths and symlinks are
rejected. The verified snapshot is kept in memory for preview and execution
and is never written to the head unit until confirmation.

The installer uses this built-in release directly. There is no ZIP picker or
import step. Updating to a newer upstream release means reviewing it,
replacing `cluster6wa/release.zip`, and updating the pinned digest together —
one reviewed byte sequence per build, never a floating download.

## Supported baseline

Installation is offered only on a **verified stock** CarPlay state. A target is
eligible when all of the following hold:

- Firmware is in the evidence-backed list. Today that is `NBTevo_Y24073J`, the
  combination the package README reports as tested (BMW F22, 6WA cluster,
  wireless Google Maps, Nov 2026). Any other firmware is *unconfirmed*, not
  rejected, until a result is documented.
- Wireless CarPlay is configured in `Connectivity.cfg`.
- The driver confirms the **6WA** cluster independently (window sticker, dealer,
  or the iDrive instrument-cluster menu). The cluster type is never inferred from
  firmware or a library size.
- No conflicting modification is present: a foreign `mm-ipod` wrapper, a
  `Connectivity.cfg` preload hook, a symbolic-link launcher, or an existing
  CarPlay Advanced installation all block the action and explain why.

## Preview, confirmation and recovery

Every action runs through a preview bound to the target identity, the package
digest and the observed state; if any of those change, the preview is invalidated
and must be presented again. A confirmation token is single-use.

The installer records the SHA-256 of the original `mm-ipod` **before** any change
(the package preserves the original as `mm-ipod.real`), then runs the reviewed
`install.sh` and verifies the observed launcher, preserved original, hook and
renderer against their digests — independently of the script exit status. A
successful install lands in **awaiting restart**; the pending operation is
promoted to *installed* only when post-restart renderer evidence is observed.

Uncertain outcomes land in **recovery required** and are never retried
automatically. Recovery covers the interruption where the original `mm-ipod` was
moved aside but the wrapper never landed — the state the upstream uninstaller
cannot restore — by verifying the preserved original against the recorded digest
before putting it back. Removal runs the reviewed `uninstall.sh` and confirms the
restored original matches the recorded evidence. Operation progress persists to
the OS configuration directory (`iDriveDeck/cluster6wa-journal.json`) without any
credentials.

