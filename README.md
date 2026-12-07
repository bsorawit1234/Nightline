<img src="assets/icon.svg" width="64" height="64" alt="">

# Nightline

**CarPlay Navigation → 6WA Cluster.** Start a route in Google Maps or Apple
Maps on an iPhone and the next turn, street and distance appear on a BMW 6WA
instrument cluster, installed and managed from the [iDriveDeck](https://github.com/inotbarnacle/iDriveDeck)
desktop installer.

Status: **implemented and unit-tested** (Milestones 1–4 of the plan). Parked
acceptance on the owner's F22 remains. See
[IMPLEMENTATION-PLAN.md](IMPLEMENTATION-PLAN.md) for the plan, decisions and
the implementation record (iDriveDeck commit, package digest, supported
baseline).

A second option, **Custom vehicle image** — the driver's own car, or another
factory picture the head unit already carries, on the *My Vehicle* tile — is
implemented and unit-tested; its on-car discovery and acceptance are still
parked, so it publishes no supported profile yet. See
[VEHICLE-IMAGE-PLAN.md](VEHICLE-IMAGE-PLAN.md).

## How it works

One additional option under **CarPlay** in the desktop installer:

1. The reviewed Cluster Navigation release is **built in**
   (`desktop-installer/cluster6wa/release.zip`, SHA-256
   `1a2127bd…8553395`). No download or file picking; on first use the installer
   verifies the ZIP against the pinned digest, its own manifest (`SHA256SUMS`,
   `bin/SIZES`), and rejects missing files, altered payloads, unsafe paths and
   symlinks. No ZIP selection or import is part of the user flow.
2. The installer reads a **read-only profile** from the head unit over SSH:
   firmware, `mm-ipod` state, wireless CarPlay configuration, other CarPlay
   modifications, recovery evidence. The 6WA cluster type is never inferred
   from firmware or library size — it needs an independent confirmation.
3. **Preview → confirm.** Installation is permitted only on a verified stock
   state with evidence-backed firmware (`NBTevo_Y24073J` today); removal only
   on a verified managed installation; conflicting modifications block both.
   The confirmation binds target identity, package digest and observed state.
4. The original `mm-ipod` digest is recorded **before** any change, the
   package's own reviewed scripts apply the change, and the result is verified
   by digest — never by exit status alone. Uncertain outcomes require an
   explicit, evidence-bound recovery. Progress persists without credentials
   in the OS config directory.

## Repository layout

| Path | Contents |
| --- | --- |
| `desktop-installer/` | The iDriveDeck desktop installer module with the Nightline feature (`cluster6wa.go`, `cluster6wa_test.go`, `main.go`, `easy.go`, `index.html`). |
| `desktop-installer/cluster6wa/release.zip` | The reviewed, unmodified Cluster Navigation release, embedded in the build. |
| `patches/nightline-cluster-6wa.patch` | The same work as a `git am`-able patch series against iDriveDeck `9ded3910ca77d628ebe381e95cbb7adb0c78738d`. |
| `IMPLEMENTATION-PLAN.md` | Plan with completed milestones and the implementation record. |
| `VEHICLE-IMAGE-PLAN.md` | Plan, decisions and implementation record for the Custom vehicle image option (`vehicleimage.go`, `vehicleimage_test.go`). |

## Development

```sh
cd desktop-installer
go build ./... && go test ./...
```

The installer embeds a staged payload that is not in this repository
(`.gitignore`d). Stage it from an iDriveDeck checkout first
(`python3 stage-payload.py ../../.. /absolute/path/to/gaugedeck-fileops`, run
from the desktop-installer directory there, and copy `payload/`,
`installer-profiles.json` and `native/fileops.c` here, or use the patch inside
an iDriveDeck checkout). EntryNav2 and full-screen test failures are known
there when those private staging assets are absent. The built-in release is
verified by `go test -run TestClusterBuiltIn` (hermetic — no environment setup).

## Licenses and notices

- This repository's code derives from **iDriveDeck** (`source/LICENSE`, MIT,
  © ID6 Apps contributors) and is offered under the same MIT license
  (`LICENSE`). The CarPlay Advanced workflow in `carplay.go` is unchanged and
  remains unexposed.
- The bundled **Cluster Navigation (carplay-6wa)** release is
  **PolyForm Noncommercial 1.0.0**. This project is a personal, non-commercial
  build: the archive is embedded unmodified with its `LICENSE`, `NOTICE` and
  vendored third-party notices intact, and must not be sold or redistributed
  commercially.
- `desktop-installer/Licenses/` carries the upstream notices for EntryNav-Apps
  and NBT-AAD.
