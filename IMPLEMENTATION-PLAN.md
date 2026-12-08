# Project Nightline Implementation Plan

**Goal:** Add one “CarPlay Navigation → 6WA Cluster” option to the existing iDriveDeck desktop installer. Drivers can start a route in Google Maps on their iPhone and see the next turn, street and distance on a supported 6WA cluster.

**Architecture:** Keep iDriveDeck as the single user interface. Embed the reviewed Cluster Navigation release as the v1 6WA package and give it its own compatibility checks, status and lifecycle. Keep the first release mutually exclusive with any existing CarPlay modification whose coexistence has not been verified.

**Stack:** iDriveDeck Go desktop installer and embedded HTML, the existing Cluster Navigation release, and an in-memory target for development.

## Current behavior and design decision

- iDriveDeck contains code for a pinned CarPlay Advanced release in HUD mode. Confirm the iDriveDeck commit used on the owner's car and check whether that workflow is exposed in its desktop installer. Nightline adds a Cluster Navigation option to that installer.
- Cluster Navigation already receives turn guidance through wireless Apple CarPlay. Its own renderer displays it on 6WA. Google Maps does not need a new API, account integration, or data field in iDriveDeck. Apple Maps is also reported to work.
- The 6WA installer declines to proceed when it detects another CarPlay modification. Sharing a hook family does not establish that the two packages can share a running session. Preserve the present CarPlay Advanced workflow and block 6WA installation on conflicting or unknown states.
- The owner tested iDriveDeck and Cluster Navigation separately on the same car and reports both working. Use that car as the v1 acceptance baseline. Record the exact iDriveDeck commit, Cluster Navigation archive digest, firmware and independently verified cluster type. The project README also reports Google Maps working on F22, 6WA and `NBTevo_Y24073J`.

## Implementation map

| File in iDriveDeck desktop installer | Change |
| --- | --- |
| `index.html` | Add the option, status, preview and supported actions. |
| `main.go` | Register preview and confirmation handlers through the existing installer dispatch pattern. |
| New `cluster6wa.go` | Own package identity, compatibility evaluation, operation policy and lifecycle coordination. |
| New `cluster6wa_test.go` | Exercise decisions and operation transitions using fake targets. |
| `README.md` | Document the embedded package, supported baseline and recovery. |

Review the existing sibling BMW Feature Installer's `internal/carplay` and `internal/journal` for proven package and recovery behavior. Reuse code only where the interfaces and repository terms permit it.

## Milestones

### 1. Package intake and compatibility

- [x] Embed the reviewed Cluster Navigation release. Pin its ZIP SHA-256 and verify the digest, manifests, payloads, paths and file types before preview or execution. Keep a stable snapshot for both.
- [x] Build a read-only profile from firmware, independently established cluster type, wireless CarPlay availability, existing CarPlay modifications and recovery evidence. Treat missing evidence as unknown and show its reason. Do not infer 6WA from firmware or a library size.
- [x] Classify the package state as stock, managed 6WA, conflicting modification or unknown. Permit install only on verified stock, permit removal only for a verified managed installation and preserve recovery evidence in ambiguous states.

### 2. Add the option to iDriveDeck

- [x] Show one option under CarPlay with statuses for available, installed, incompatible, unconfirmed and conflicting. Explain the Google Maps and Apple Maps flow in one line.
- [x] Preview the selected target, package, intended action, eligibility and restart requirement. Bind confirmation to the target identity, package digest and observed state. Refresh or invalidate the preview if any changes.
- [x] Preserve any CarPlay Advanced workflow exposed by the chosen iDriveDeck baseline. Check conflicts before either action writes to the target and show why an action is blocked. Migration is outside v1.

### 3. Implement lifecycle and recovery

- [x] Integrate the reviewed upstream package through the installer’s existing operation interface. Record recovery evidence before any change. Serialize operations per target and persist progress without credentials.
- [x] Distinguish installed, awaiting restart, removed and recovery required. Verify observed state independently of script exit status. After interruption, recheck the same target before offering recovery and never automatically retry an uncertain change.
- [x] Verify the original state after removal. Cover interruption after the original `mm-ipod` is moved aside but before the wrapper is in place, when the upstream uninstaller cannot restore it. Define how to confirm the original backup and when to require manual recovery.

### 4. Validate and release

- [x] Test supported stock, unsupported firmware, unidentified cluster, existing CarPlay Advanced, foreign modifications, altered package, stale preview, changed target and repeated confirmation.
- [x] Use fake targets for successful install and removal, restart, disconnect before and after mutation, and failed verification. Check the existing iDriveDeck flow for regressions and test conflicts in both directions where the Advanced workflow is exposed. Run `go test ./...` from the desktop installer as part of implementation.
- [ ] Use IDEmu for HMI checks where applicable. Run parked acceptance on the owner's car using the integrated iDriveDeck workflow, from preview through installation, guidance on the physical 6WA, restart and removal. Check route start, reroute, route end, Bluetooth playback, restart and removal. Record exact firmware, cluster type and package digest.
- [x] Embed the reviewed release with its license and notices intact for this personal, non-commercial build.

## Acceptance

One iDriveDeck option takes an eligible user from preview through installation, status and removal using the embedded release. Unknown targets and conflicting CarPlay states cannot reach execution. On the verified vehicle profile, a wireless Google Maps route updates the physical 6WA display, ending the route clears guidance, and removal restores the observed original state. Publish the supported profile from actual results.

## References

- [iDriveDeck CarPlay installer](../idrive-deck/source/tools/desktop-installer/carplay.go)
- [BMW Feature Installer](../bmw-feature-installer/README.md)
- Cluster Navigation README, manifest and license in the supplied `bmw-carplay-cluster-navigation-main` folder.

## Implementation record (2026-12-07)

- **iDriveDeck baseline:** commit `9ded3910ca77d628ebe381e95cbb7adb0c78738d` (origin `inotbarnacle/iDriveDeck`, branch `main`). Verified: the pinned CarPlay Advanced workflow (`carplay.go`, st1ng v1.3.0, HUD mode) exists in the code but is **not exposed** in this desktop installer — `perform()` rejects the `CarPlay` flag and no UI control sets it. Nightline preserves that behavior unchanged and blocks 6WA installation whenever a CarPlay Advanced plugin (`/var/opt/hmi/data/rw/Plugins/CarPlayMenu`) or preload hook is detected.
- **Cluster Navigation archive digest:** SHA-256 `ba750b9cc2a5c7fbb3309d50bb6e6f397f61f7d9ed6d36273733df8bff4a3ed9` (`bmw-carplay-cluster-navigation-main.zip`, 148078 bytes, 31 files), pinned in `cluster6wa.go` and verified by `TestPinnedClusterReleaseZIP` (run with `NIGHTLINE_CLUSTER_ZIP=<path>`). The Nightline build embeds the Thai edition (cText UTF-16BE fix + wire logging) re-packed from this source, pinned at `1a2127bd2e3b72d9d8d7d128cce14df39a04d1b0887bc6376513223528553395`.
- **Acceptance baseline (pending parked vehicle run):** BMW F22, 6WA cluster (operator-confirmed), firmware `NBTevo_Y24073J`, wireless CarPlay with Google Maps; package README reports the same combination working (Nov 2026). Cluster type is never inferred from firmware or library size — it requires the driver's independent confirmation in the UI.
- **Licenses (decided 2026-12-07):** Cluster Navigation is PolyForm Noncommercial 1.0.0. Nightline is a personal, non-commercial build, so the reviewed unmodified release (with its LICENSE/NOTICE and vendored third-party notices intact) is **embedded in the installer** as `desktop-installer/cluster6wa/release.zip`; the pinned digest is verified on first use. The build and its outputs must not be sold or distributed commercially.
- **Delivered files:** `cluster6wa.go` (embedded package verification, profile, evaluation, lifecycle, journal), `cluster6wa_test.go` (fake-target coverage), `easy.go` (shared `dialTarget`, request/outcome fields, dispatch), `main.go` (`cluster-check`/`cluster-preview`/`cluster-confirm` handlers), `index.html` (CarPlay section), `cluster6wa/release.zip` (embedded reviewed release), `README.md` (provenance, baseline, recovery).
- **Test status:** `go test ./...` from the desktop installer passes except four pre-existing failures that require private staged assets absent from this checkout (EntryNav2 archives and the full-screen bundle: `TestEntryNav*`, `TestStageEntireFullscreenBundle`, `TestStagedOnlyLockRecoveryInstallsAllApps`, `TestFullscreenInstallBacksUpReplacedMenus`); confirmed identical on the clean baseline via `git stash -u`.
