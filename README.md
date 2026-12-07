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

## How it works

One additional option under **CarPlay** in the desktop installer:

1. Import the reviewed Cluster Navigation release ZIP (pinned SHA-256
   `ba750b9c…4a3ed9`). Missing files, altered manifests or payloads, unsafe
   paths and symlinks are rejected; the verified snapshot is kept for the
   session.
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
| `patches/nightline-cluster-6wa.patch` | The same work as one `git am`-able patch against iDriveDeck `9ded3910ca77d628ebe381e95cbb7adb0c78738d`. |
| `IMPLEMENTATION-PLAN.md` | Plan with completed milestones and the implementation record. |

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
there when those private staging assets are absent. To verify the pinned
release against a local copy of the ZIP:

```sh
NIGHTLINE_CLUSTER_ZIP=/path/to/bmw-carplay-cluster-navigation-main.zip \
  go test -run TestPinnedClusterReleaseZIP ./desktop-installer/
```

## Licenses and notices

- This repository's code derives from **iDriveDeck** (`source/LICENSE`, MIT,
  © ID6 Apps contributors) and is offered under the same MIT license
  (`LICENSE`). The CarPlay Advanced workflow in `carplay.go` is unchanged and
  remains unexposed.
- The **Cluster Navigation (carplay-6wa)** package is
  **PolyForm Noncommercial 1.0.0** and is **never bundled** in the installer.
  Drivers import their own copy of the reviewed release at runtime.
- `desktop-installer/Licenses/` carries the upstream notices for EntryNav-Apps
  and NBT-AAD.
