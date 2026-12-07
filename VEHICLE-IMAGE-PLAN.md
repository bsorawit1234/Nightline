# Feature Plan: Custom Vehicle Image

**Goal:** One new option in the iDriveDeck desktop installer — **Custom vehicle
image**. The driver picks a picture of their own car, the installer shows a
preview, and on confirmation replaces the 2D hero picture on the *My Vehicle*
tile of an NBT Evo (ID6) head unit. The change is verified by digest, keeps the
factory picture recoverable, edits no stock file in place, and changes no coding.

**Status:** Milestones 2–4 are **implemented and unit-tested** in
`desktop-installer/vehicleimage.go`. Milestone 1 (read-only discovery on the
owner's F22) and Milestone 5 (parked acceptance) need the car and remain open;
until they are done, every path in this document is an expectation from prior
art, not an observation. This plan follows
[IMPLEMENTATION-PLAN.md](IMPLEMENTATION-PLAN.md).

## Why this feature

Replacing the vehicle picture is one of the most requested NBT Evo
modifications, and the community does it three ways: by hand over SSH (a PNG
copied into the HMI asset tree), by swapping in a different factory picture or
changing `BAUREIHE` coding, or with a turnkey tool (Wayglass "Own vehicle
picture", NBT EVO Studio, TurboCode). The hand route has no verification and a
known integrity trap; the turnkey routes are closed or in-car-only.

Nightline already has the hard parts for doing this properly: SSH to the head
unit with host-key trust (`dialTarget`), staged upload with byte-for-byte
read-back verification (`clusterStage`), read-back of head-unit files
(`readHUFile`), a credential-free operation journal, single-use preview tokens
bound to target and state, and a preview → confirm UI. The feature is therefore
mostly policy and verification, not new machinery.

## Prior art (checked 2026-12-08)

The mechanism is well documented and commercially sold; **no open-source
implementation of the hero-image swap was found**. What exists:

| Kind | Example | What it proves / lacks |
| --- | --- | --- |
| Forum how-to | [car1337](https://car1337.com/threads/changing-car-image-in-nbt-evo-id6.186/), [davidpetric.com](https://davidpetric.com/2024-06-21/nbt-evo-id6-hacking-the-car-image), [BimmerGuide.de](https://www.bimmerguide.de/nbt-evo-eigens-autobild-im-display-anzeigen) | Three independent sources agree on the spec and the path. None verifies the write, none keeps a backup, none handles an interrupted change. |
| Commercial closed tool | [TurboCode Car Image Replacer](https://turbocode.shop/bmw-car-image-replacer) ($100, Windows), NBT EVO Studio | The UX bar: auto-detect the car in the photo, trim transparent margins, scale, centre, convert; automatic backup on HU and/or USB; restore; automatic head-unit reboot; wired/remote/USB transports; claims NBT EVO **ID5 and ID6**, BMW / Supra / Rolls-Royce. |
| Free closed tool | [Wayglass NBT Tools](https://wayglass.info/nbt-tools) | In-car menu, install from USB, restore factory, reboot; states **ID6 only** — it explicitly does *not* change the picture on ID5 units. Contradicts TurboCode's ID5 claim, so ID5 support stays unverified. |
| Open-source toolkit | [vandelayautollc/nbt-evo-toolkit](https://github.com/vandelayautollc/nbt-evo-toolkit) (MIT) | The resource pipeline and LMPC rules, plus the 3D-model route. Its 2D `--hero` override is explicitly **not ported**. |
| Open-source neighbours | [Sq00ky/Supra-iDrive6-Android-Auto #55](https://github.com/Sq00ky/Supra-iDrive6-Android-Auto/issues/55), [deathwalker80/nbt-aa-tile](https://github.com/deathwalker80/nbt-aa-tile), [tom-pryor/nbtapps](https://github.com/tom-pryor/nbtapps), [FreZZZeR/nbtevo-diag](https://github.com/FreZZZeR/nbtevo-diag) | Icon/tile asset swapping by `find` discovery; signed package distribution; on-HU fault-code reading over HSFZ/UDS. None touches the hero picture. |

So the contribution here is not the discovery of the trick — it is doing it with
evidence: discovery instead of assumed paths, digest verification instead of
exit status, a backup and a recovery ladder instead of "copy the file back
yourself", and a preview the driver confirms before anything is written.

### The GitHub ecosystem around this head unit

The [`nbt-evo` topic](https://github.com/topics/nbt-evo) has ~30 public
repositories and none of them replaces the vehicle picture. The relevant ones:

| Repo | Why it matters here |
| --- | --- |
| [st1ng/nbtevo-carplay-advanced](https://github.com/st1ng/nbtevo-carplay-advanced) (191★) | The CarPlay Advanced hook family Nightline's bundled release vendors. |
| [zelnkup/bmw-carplay-cluster-navigation](https://github.com/zelnkup/bmw-carplay-cluster-navigation) | **The upstream of `cluster6wa/release.zip`** — README matches the bundled release (F22, 6WA, `NBTevo_Y24073J`, Google Maps, Nov 2026, PolyForm Noncommercial). Confirms this project's provenance. |
| [inotbarnacle/iDriveDeck](https://github.com/inotbarnacle/iDriveDeck) | The installer Nightline extends. |
| [NBTFoundry/manager](https://github.com/NBTFoundry/manager) + SDK/apps (MPL-2.0) | An app platform that installs and runs applications from the iDrive menu. A possible *distribution* route for this feature later — not a dependency. |
| [tom-pryor/nbtapps](https://github.com/tom-pryor/nbtapps) (141★) | Signed `.nbtpkg` distribution with SHA-256 pinning — the same trust model this installer uses. |
| [Mr-Pingu/nbt-evo-screen-utility](https://github.com/Mr-Pingu/nbt-evo-screen-utility) (MIT) | Streams the head unit's live screen over Ethernet (a QNX helper + TCP 5555). This is the missing piece for **visual** verification — see D15. |
| [vandelayautollc/nbt-evo-toolkit](https://github.com/vandelayautollc/nbt-evo-toolkit) (MIT) | Resource pipeline, LMPC rules, 3D-model route; `--hero` not ported. |
| [Sq00ky/Supra-iDrive6-Android-Auto](https://github.com/Sq00ky/Supra-iDrive6-Android-Auto), [deathwalker80/nbt-aa-tile](https://github.com/deathwalker80/nbt-aa-tile) | Asset-swapping practice: `find`-based discovery, `widgetasset` vs `assetDB`, per-brand trees, backup + restore scripts. |
| [thepetric/BMW_coding](https://git.davidpetric.com/thepetric/BMW_coding) (Gitea, MIT) | The TurboCode author's guide repo: PDF guides, the `scp` binary for NBT, and a 378×243 template PNG (`assets/f32.png`). Documentation, not tooling. |

**Two facts from prior art change this plan's design** and are carried into the
decisions below: the hero asset is *not always a single loose file* (on at least
some EntryNav2 units it is a directory containing `id6hero_<chassis>.png`), and
*replacing the file does not always take effect* (reported on an F40 and on an
EntryNav2 F36: the new file is present on disk, the menu still shows the
original).

## Where the picture comes from

The feature ships no artwork (D12); the driver supplies the image. The routes
people actually use, in rough order of quality:

1. **A factory hero already on the head unit.** Every NBT Evo carries heroes for
   ~30 series (`hero_myvehicle_F06 … G32` under `bmw/id6l/…`, `F90/F97/F98`
   under `bmwm/id6l/…`). Copying another model's file is the cheapest trick in
   the community — correct dimensions, correct transparency, factory lighting —
   and needs no image editing at all. It is also a *same-device* copy of
   artwork the driver's own unit already contains. Recorded as D16.
2. **The driver's own photograph, background removed.** What "a picture of my
   own car" means. Wayglass's browser editor crops, removes the background and
   exports `nbt-hero.png`; TurboCode auto-detects the car, trims transparent
   margins, scales and centres; the community otherwise uses general AI
   background removers. The factory look is a front three-quarter view with even
   light, so a casual photo needs framing work — which is what the *Prepare*
   action (D14) is for.
3. **Extracted from firmware.** The BTLD/SWFL flash files and PSdZData contain
   the same HMI tree as the head unit, so heroes for models this unit does not
   carry can be extracted from the driver's own licensed PSdZData (this is what
   `nbt-evo-toolkit` asks for). Larger effort, and it needs the driver to
   already have the firmware.
4. **A render.** Either a 3D model rendered headlessly (the un-ported `--hero`
   path renders hero PNGs with Playwright + Chromium), a configurator screenshot,
   or a game/Blender render. Highest quality, highest effort.
5. **AI-generated.** Emerging in this scene — the toolkit above is an agent
   workspace, and a contributor in the Sq00ky thread is building an app that
   draws icons from a description. Fine as a source; the installer treats the
   result like any other PNG.
6. **Free PNG stock sites** (pngimg, toppng, freeiconspng). Usually the wrong
   angle, wrong scale, and often CC BY-NC — the plan does not point anyone at
   these.

Paid remote-install services (Instagram/TikTok sellers, $100 Windows tools) are
the reason this is worth doing well rather than the reason it is hard.

## Scope

| In scope | Out of scope |
| --- | --- |
| The 2D hero picture on the *My Vehicle* tile (`hero_myvehicle_<SERIES>`) | The rotatable 3D vehicle model (`.rsvi`/`.pbx`/`.pbw`, `.nbtcar`) |
| NBT Evo with the ID6 interface | ID5 interface (support is contested — see Risks), EntryNav2, MGU / iDrive 7+ |
| Two sources: the driver's own picture (uploaded from the desktop app) or another factory hero already on the unit (D16) | Pictures pulled from a USB stick in the car (see D5) |
| Install, remove, recover, digest verification | Coding changes (`BAUREIHE`, `HMI_Brand`) |
| Coexistence with an installed 6WA package | Clock bitmaps, welcome screen, boot animation, other assets |
| Original MIT code in this repository | Redistribution of BMW artwork |

## Architecture and decisions

Keep iDriveDeck as the single user interface, as in v1. The feature is one new
`<fieldset>` beside **CarPlay**, three new actions (`hero-check`,
`hero-preview`, `hero-confirm`), and one new self-contained Go file. It shares
`dialTarget`, `remote.run`, `readHUFile`, `digest` and the operation mutex; it
does not touch the 6WA state machine.

**D1 — 2D hero picture only.** The tile picture is a loose PNG selected by a
variant-gated bundle; the drive-mode car is a live 3D render and needs a
different mechanism. Mixing them would put a mesh authoring toolchain in v1.
The 3D route is recorded as a v2 candidate.

**D2 — Discover every path; assume none.** Series name, brand folder (`bmw`,
`bmwm`, `mini`, `rr`, …), HMI line (`id5`, `id6l`, …) and the `ID5`/`ID6` tree
all vary by coding, firmware and brand. BimmerGuide's listing of a real unit
shows `hero_myvehicle_F22` under `bmw/id6l/assetDB/Domains/Main/Heroes/` — the
expected target for this project's F22 baseline — but that is an expectation to
confirm, not an input. Milestone 1 enumerates the real files with one read-only
`find` for **both** `hero_myvehicle_*` and `id6hero*`, in `assetDB` *and*
`widgetasset` (the Sq00ky work found a tile icon only in `widgetasset`, so
searching one tree misses assets), and records whether each candidate is a
**file** or a **directory** (on at least one EntryNav2 unit the hero is a
directory `hero_myvehicle_F36/` containing `id6hero_f36.png`). The installer
refuses to act on any shape it did not observe and was not written for.

**D3 — No coding change.** Changing `BAUREIHE` or `HMI_Brand` would alter the
vehicle's reported identity to reach a different factory picture. That is a
larger blast radius than a picture and is not what the driver asked for.

**D4 — Rename-over with a preserved backup; never write a stock file in
place.** The live hero PNG is a hard link to an LMPC-manifested repository file,
and `LinkManagerHU` hashes manifest-listed files and raises a DTC on repeated
mismatch. The install therefore: creates `<live>.orig` as a link to the signed
inode, writes the new picture as a *new* file in the same directory, then
renames it over the path. The signed inode is never mutated. The alternative —
registering our own ungated resource bundle so the last registration wins —
touches no stock file at all and is strictly safer, but needs a protobuf index
builder; it is the v2 fallback if a DTC is ever observed (see D13).

**D5 — The picture travels as bytes through a new local endpoint.** The browser
cannot give the app a filesystem path, so the file input's bytes are sent as
base64 to `hero-preview` under a raised body cap. The transport to the car is
the installer's existing `umask 077; set -C; cat > …` staging with read-back
verification — deliberately not `scp`, which NBT Evo units do not ship (the
community copies an `scp` binary onto the head unit to use WinSCP). A USB-stick
source is not offered: this installer already needs SSH, so a laptop is
connected by definition, and a second byte source would double the test matrix
for no user gain.

**D6 — Verify by digest read back from the head unit, never by exit status.**
Every staged and every installed file is read back with `readHUFile` and
compared to a locally computed SHA-256. The head unit has no hash utility, so
the digest is always computed in the desktop app.

**D7 — Stock state is proven by comparing the live file to the repository
copy.** The repository path is derived from the live path
(`/fs/sda0/opt/hmi/…` → `/fs/sda0/repository/istep/opt/hmi/…`). Reading both
back and hashing them locally decides `stock` without link-count heuristics, and
yields the original digest that removal and recovery are bound to. Both the
derivation and the claim that the live tree is linked from a signed repository
come from a single reverse-engineering source, so Milestone 1 must confirm the
repository path exists on this unit; if it does not, `stock` falls back to "no
backup marker, no journal op, no symlink" and recovery keeps only rung 1 and
rung 3.

**D8 — A separate journal file, parallel lifecycle code.**
`vehicle-image-journal.json` beside `cluster6wa-journal.json`, with its own op
type. Hero operations must not appear in `targetClusterOps`, because the 6WA
restart-promotion logic inspects the latest op for that target. Some duplication
is accepted to keep the released 6WA path bit-identical; factoring a shared
journal helper is a later refactor, not part of this feature.

**D9 — Restart is explicit and separately confirmed.** The HMI caches resources
at startup, so the picture appears only after `appreset` or a power cycle. The
installer finishes in `awaiting_restart` and tells the driver to restart iDrive
while parked (the wording the 6WA flow already uses). An in-app "Restart iDrive
now" action may be added later; it is not part of v1 because it interrupts
navigation, phone and media.

**D10 — No CSP change and no thumbnail in v1.** `main.go` serves
`default-src 'none'`, which blocks `data:` and `blob:` images. Showing a preview
would need `img-src 'self' data:`. v1 reports dimensions, colour type, byte size
and digest as text instead; the driver looks at the picture on their own
desktop. A visual preview is a v2 candidate.

**D11 — Recovery is a ladder, and each rung is digest-bound.** (1) `<live>.orig`
present and matching the recorded original digest → rename it back.
(2) `.orig` lost but the repository copy present and matching the recorded
original digest → copy it to a new file beside the live path and rename over.
(3) Neither → `recovery_required`, with the recorded original digest published
so any candidate file can be verified by hand, plus the manual SSH command
string (the shape of `clusterManualRecovery`). Recovery never writes a file
whose digest it has not checked.

**D12 — The installer ships no artwork; both sources are the driver's own.**
The picture is either a PNG from the driver's machine or a file already on the
driver's head unit (D16). No BMW artwork is embedded in this repository, no
example picture ships, and the journal stores nothing but digests. Note in the
UI that a number plate in a photograph will be visible on the screen, and that a
firmware update restores the factory picture.

**D13 — If a DTC is ever observed after install, this design is wrong for that
firmware.** The fallback is the ungated bundle override (D4), which is added
rather than patched in. This is a stop-the-line condition, not a known issue.
Fault codes can be read from the head unit itself over HSFZ/UDS without an OBD
adapter (see `FreZZZeR/nbtevo-diag`), so this evidence does not depend on the
driver owning a diagnostic tool — but reading codes is out of scope for v1 and
is recorded as an evidence source for acceptance.

**D14 — A local "prepare picture" action, not an in-app editor.** The commercial
bar is a tool that crops, scales and centres any photo into the required
format. v1 matches the convenience without touching the CSP: *Prepare* takes the
bytes from the same file input, trims transparent margins, scales
proportionally, centres them on a transparent 378×243 RGBA canvas, and returns
the result so the browser saves it as a **download on the driver's own disk**.
The driver opens that file to look at it — this is what replaces the in-app
thumbnail D10 rules out — then uploads it through the normal path. Nothing is
re-encoded silently on the way to the car, so the previewed digest is still the
installed digest (D6), and no `img-src` relaxation is needed.

**D15 — "Written" is not "visible".** There are documented cases where the
replaced file is on disk — readable back in WinSCP with the new bytes — while
the menu still shows the factory picture (an F40, and an EntryNav2 F36 after a
reboot and overnight). The likely cause is that the HMI resolved a different
bundle than the file that was edited. This plan therefore treats a
non-effect as a **failure**: installation is `awaiting_restart` until the driver
confirms the picture is visible, and a confirmed non-effect moves the unit to
`unsupported-on-this-unit`, triggers the revert, and is recorded — never
reported as installed. Escalation options, in order: write every discovered
candidate; include the repository copy; fall back to the ungated bundle override
(D4/D13). Shipping "the bytes were written" as success would be exactly the
failure mode the forum reports describe.

Visual evidence is available: [Mr-Pingu/nbt-evo-screen-utility](https://github.com/Mr-Pingu/nbt-evo-screen-utility)
(MIT) streams the head unit's screen over Ethernet, so Milestone 1 and 5 capture
before/after frames instead of relying on memory. It is used as a **bench tool
only** in v1 — it uploads its own QNX helper and opens TCP 5555, which this
installer will not do on a driver's behalf without reviewing that payload as its
own package. Automating the check (capture a frame, compare the tile region to
the installed picture) is a v2 candidate.

**D16 — "Use another factory picture" is a first-class, cheaper action.** The
unit already contains heroes for ~30 series, and copying one of them is the
community's most common move: no image preparation, no upload, no colour-space
or cropping judgement, and the artwork is already on the driver's own head unit.
It is also the safest possible way to prove the write path works on a given
unit — if a factory-to-factory swap does not appear, nothing else will (D15),
and the unit is `unsupported` before any custom picture is involved. v1
therefore offers two sources: *factory hero from this unit* (a list built by
discovery) and *your own picture* (upload, with *Prepare*). Both go through the
same preview, the same rename-over, the same verification and the same removal.

## Implementation map

| File | Change |
| --- | --- |
| New `desktop-installer/vehicleimage.go` | Discovery profile, picture validation, the local *Prepare* conversion, state classification, evaluation, preview binding, install/remove/recover, journal. |
| New `desktop-installer/vehicleimage_test.go` | Fake-target coverage for validation, prepare, states, transitions, binding and the recovery ladder. |
| `desktop-installer/easy.go` | New request fields (`Hero`, `HeroOp`, `HeroToken`, `HeroImage`) and dispatch, following the `Cluster`/`ClusterOp`/`ClusterToken` pattern. |
| `desktop-installer/main.go` | Register `hero-prepare`, `hero-check`, `hero-preview`, `hero-confirm` with their own body cap; keep `DisallowUnknownFields` and the origin/host checks. |
| `desktop-installer/index.html` | New `<fieldset id="vehicle-image">`: file input, *Prepare* button, check/install/remove/recover buttons, confirmation row, status line; hidden and disabled for EntryNav2 like `#carplay-menus`. |
| `README.md` | Feature paragraph, the discovery-based compatibility statement, and the recovery ladder. |
| `VEHICLE-IMAGE-PLAN.md` | Implementation record: discovered paths, firmware, digests, acceptance evidence. |

No change to `cluster6wa.go`, `cluster6wa/release.zip`, `install.go`,
`entrynav.go`, `carplay.go` or `native/fileops.c`.

## Head-unit contract

### Discovery profile (read-only, one SSH session)

`inetd` throttles SSH logins, so the whole profile is one script on one session,
in the style of `clusterProfileScript` — only utilities the reviewed package
already relies on (`test`, `cat`, `grep`, `wc`, `sed`, `find`), always exiting
zero so partial evidence is still reported:

```sh
find /fs/sda0/opt/hmi -name 'hero_myvehicle_*'      # candidate heroes
find /fs/sda0/opt/hmi -iname 'id6hero*'             # directory-form heroes
# per candidate, all read-only:
test -d "$live"            # directory form → enumerate its PNGs
test -L "$live"            # symlink → foreign
wc -c < "$live"            # size
test -e "$live.orig"       # backup marker
wc -c < "$live.orig"
test -e "$repo"            # derived repository path
wc -c < "$repo"
cat /opt/sys/etc/nbt_version.txt
echo profile=done
```

Go then filters candidates to `…/assetDB/Domains/Main/Heroes/…`, parses brand,
line and series out of the path, reads the live / backup / repository bytes with
`readHUFile` and hashes them locally. The `profile=done` sentinel is required,
as in the 6WA profile.

### State machine

| State | Evidence | Permitted actions |
| --- | --- | --- |
| `stock` | exactly one candidate, digest(live) == digest(repository), no `.orig`, no managed journal op | install |
| `managed` | journal op for this target, `.orig` present, digest(`.orig`) == recorded original, digest(live) == recorded image digest | remove |
| `interrupted` | `.orig` present but live missing, or a leftover `<live>.new` / staging folder | recover |
| `damaged` | managed markers present but a digest does not match | recover |
| `foreign` | digest(live) != digest(repository) and no managed op, or live is a symlink | none — report manual guidance |
| `incompatible` | no candidate found (ID5, EntryNav2, MGU), or only directory-form candidates | none |
| `unsupported` | a completed install the driver confirmed had no visible effect (D15) | remove |
| `unknown` | incomplete or contradictory evidence | none |

Ambiguity (several candidates — more than one brand or line tree): the preview
lists every candidate, the driver confirms, and the install writes all of them
in one transaction, rolling back any already-written candidate if a later one
fails verification.

Shape gate: v1 implements only the **single extension-less file** shape
(`…/Heroes/hero_myvehicle_F22`) documented for NBT Evo ID6. A **directory**
candidate (`…/Heroes/hero_myvehicle_F36/id6hero_f36.png`, seen on EntryNav2) is
reported as `incompatible` with the reason "directory-form hero asset", because
the two reported EntryNav2 attempts did not take effect and there is no evidence
to build on. Guessing there would produce exactly the silent non-effect D15
forbids.

### Install (single session, `mount -uw` guarded)

1. Record digest(live) as the original digest **before** any change.
2. `mount -uw /fs/sda0 || exit 1` — on failure nothing was touched; report it.
3. Stage the picture to `/fs/sda1/opt/heroimage-<nonce>/hero.bin` with
   `umask 077; set -C; cat > …`, then read back and compare bytes.
4. `cp` the staged file to `<live>.new` — **same directory as the destination**,
   so step 6 is a real atomic rename; a cross-filesystem `mv` would be
   copy-and-unlink and could leave a partial file live. Read back and compare.
5. `ln <live> <live>.orig` when `.orig` is absent; verify digest(`.orig`) ==
   recorded original digest.
6. `mv <live>.new <live>`.
7. Read `<live>` back and compare SHA-256 with the previewed image digest.
8. `rm -rf` the staging folder; `mount -ur /fs/sda0`.
9. Journal → `awaiting_restart`, then `installed` only once the driver confirms
   the picture is **visible** on the *My Vehicle* tile and the digest still
   matches. A confirmed non-effect moves the unit to `unsupported` and offers
   removal (D15) — the digest match alone is never sufficient.

A failure at any step leaves the journal at `recovery_required` with the manual
command string; the installer never silently retries an uncertain write.

### Remove

`mount -uw` → verify digest(`.orig`) == recorded original → `mv <live>.orig
<live>` → read back and compare → `mount -ur` → journal `removed`. A second
remove on an already-stock unit reports "nothing to remove" without writing.

### Picture validation (desktop side, before any preview)

Parse the IHDR chunk directly — `png.DecodeConfig` reports width, height and a
colour model but **not** bit depth or interlace, and accepts interlaced input
(verified against Go 1.27), so it cannot be used to enforce the spec:

| Check | Required |
| --- | --- |
| Signature and decodable with `image/png` | yes |
| Width × height | 378 × 243 |
| Bit depth | 8 |
| Colour type | 6 (truecolour with alpha) |
| Compression / filter methods | 0 / 0 |
| Interlace method | 0 (Adam7 rejected) |
| `acTL` chunk (animated PNG) | absent |
| Byte size | ≤ 4 MB |

The file is never re-encoded: the bytes the driver chose are the bytes that go
to the car, so the previewed digest and the installed digest are the same value.

## Milestones

### 1. On-car discovery and baseline evidence (read-only)

- [ ] Run the discovery profile against the owner's F22 over SSH. Record firmware, HMI tree, brand folder, line folder, series name, live path, repository path, candidate **shape** (file or directory) and all digests. Search `assetDB` and `widgetasset`, and both `hero_myvehicle_*` and `id6hero*`.
- [ ] Confirm the expected baseline shape from prior art — BimmerGuide lists `hero_myvehicle_F22` under `bmw/id6l/assetDB/Domains/Main/Heroes/` — and record whether this unit matches. A directory-form candidate stops the feature here (shape gate).
- [ ] Capture a screenshot of the *My Vehicle* tile before the change, so the artifact being replaced is identified rather than assumed (the drive-mode car is a 3D render and must not be confused with it). `Mr-Pingu/nbt-evo-screen-utility` (MIT) streams the screen over the same Ethernet link; use it as a bench tool for before/after frames.
- [ ] List the factory heroes present on this unit (D16) and record how many are usable as a source.
- [ ] Confirm exactly how many candidates exist on this unit and fix the ambiguity policy against that evidence.
- [ ] Read fault codes before the work so the post-change comparison is meaningful. No writes in this milestone.
- [ ] Write the results into the implementation record below and mark every path in this plan that discovery contradicts.

### 2. Picture intake, validation and preview binding

- [x] Add the IHDR validator and the digest computation, with a table-driven test over malformed and out-of-spec pictures.
- [x] Add `hero-check`, `hero-preview`, `hero-confirm` to `main.go` with their own `MaxBytesReader` cap (base64 of a 4 MB PNG is ≈ 5.4 MB) and confirm the server's 6-second `ReadTimeout` still covers it.
- [x] Add the request fields and dispatch in `easy.go`, reusing `dialTarget`, the platform check and the trust-prompt outcome unchanged.
- [x] Bind the preview token to target identity, fingerprint, discovery state hash **and image digest**, storing the picture bytes in a single-use, size-capped, TTL-expiring in-memory record. `hero-confirm` accepts a token and a digest only — it never takes new bytes.
- [x] Add the UI section: file input, buttons, confirmation row, status text, and the same EntryNav2 hiding as `#carplay-menus`. No CSP change (D10).
- [x] Add the *Prepare* action (D14): bytes in → trim transparent margins → proportional scale → centre on a transparent 378×243 RGBA canvas → returned for the browser to save as a download. Offline, unit-testable against synthetic inputs, and the only place the feature re-encodes an image.
- [x] Preview text states target, candidate paths, the picture's dimensions and digest, the intended action, the eligibility reason and the restart requirement.

### 3. Install lifecycle

- [x] Implement discovery-driven install as specified: guarded `mount -uw`, staged upload with read-back, same-directory `.new`, `ln` backup, atomic rename, digest verification, `mount -ur`, staging cleanup.
- [x] Implement both sources (D16): an uploaded picture, and a factory hero copied from another path on the same unit (no upload; the source bytes are read and hashed first, so the same verification applies).
- [x] Record the original digest before any change and persist the journal op without credentials.
- [x] Distinguish `installed`, `awaiting_restart`, `unsupported` and `recovery_required`; never infer success from an exit status.
- [x] Serialize per target through the existing operation mutex; an in-flight 6WA operation and an in-flight image operation cannot overlap.

### 4. Remove and the recovery ladder

- [x] Implement remove with digest verification against the recorded original, and the no-op path for an already-stock unit.
- [x] Implement recovery rung 1 (`.orig`) and rung 2 (repository copy), each writing only a digest-verified file.
- [x] Implement rung 3: `recovery_required` with the recorded original digest and the manual SSH command string.
- [x] Cover interruption after the backup link but before the rename, and after the rename but before verification; the installer rechecks the same target before offering recovery and never auto-retries.
- [x] Verify that removal returns both the live path and the repository path to their recorded digests.

### 5. Validate and release

- [x] `go build ./... && go test ./...` from `desktop-installer`, with no regression in the existing 6WA or EntryNav2 flows.
- [ ] Prove the write path first with a **factory-to-factory swap** (D16): put a different series' hero in place, capture the frame, and confirm it appears. If that does not appear, the unit is `unsupported` and no custom picture is attempted.
- [ ] Parked acceptance on the owner's F22: discovery → preview → confirm → picture **seen** on the tile after `appreset` → still correct after a full power cycle → remove → factory picture back. Record firmware, series, paths, digests and whether a restart beyond `appreset` was needed.
- [ ] Record the outcome if the picture does not appear despite a matching digest: that unit is `unsupported`, the change is reverted, and the escalation order in D15 is what gets investigated next — not shipped as success.
- [ ] Read fault codes after install and after removal; any new DTC stops the line (D13).
- [ ] Publish the acceptance result in `README.md` and the implementation record: the supported profile, the discovered paths and whether a restart beyond `appreset` was needed. Confirm no BMW artwork and no driver picture is committed.

## Acceptance

One installer option takes an eligible driver from a picture on their desktop,
through preview and confirmation, to their own car **seen** on the *My Vehicle*
tile — with the factory picture recoverable at every point, every write verified
by digest read back from the head unit, no stock file edited in place, no coding
changed, and no action reachable on a unit whose state was not observed. A write
that verifies but does not appear is recorded as unsupported and reverted, not
reported as installed. Unknown, foreign and ambiguous states cannot reach
execution. Published supported profile comes from actual acceptance results, not
from firmware names.

## Test matrix

Fake targets only, in the style of `cluster6wa_test.go`:

- **Validation:** correct picture; 377×243; 378×244; bit depth 16; colour type 2 (no alpha); interlaced; `acTL` present; truncated; not a PNG; 4 MB + 1 byte; a picture that decodes but whose IHDR lies.
- **Prepare:** margins trimmed; aspect ratio preserved; centred; output exactly 378×243 RGBA non-interlaced and itself passing validation; byte-deterministic for identical input; a picture smaller than the canvas is not upscaled past its own resolution without saying so; non-image input rejected.
- **Discovery:** one candidate; several candidates (multiple brands/lines, `bmw` + `bmwm`, `mini`); none (ID5, EntryNav2, MGU); directory-form candidate → `incompatible`; a hero found only under `widgetasset`; symlinked live file; missing repository copy; incomplete profile without the `profile=done` sentinel.
- **States:** every row of the state table, plus `managed` after the picture was changed behind the installer's back, and `unsupported` after a confirmed non-effect.
- **Binding:** missing token; token for another target; stale state hash; image digest different from the previewed one; expired preview; a token used twice.
- **Install:** success with digest verification; `mount -uw` failure changes nothing; staged-upload mismatch aborts; post-rename digest mismatch → `recovery_required`; interruption at each step boundary; ambiguity rollback when the second candidate fails.
- **Sources (D16):** uploaded picture; a factory hero from another series; a factory hero from another brand tree; a source identical to the current picture (reported, not written); an unreadable source path; a source that is not a valid 378×243 PNG.
- **Remove/recover:** success; no-op; `.orig` missing with a valid repository copy; both missing; repository digest mismatch; second removal.
- **Coexistence:** image install with the 6WA package installed, with it `awaiting_restart`, and with it in a conflicting state; both directions of operation serialization.
- **Journal:** persists across reloads, holds no credentials, and never surfaces a hero op to `targetClusterOps`.

## Risks and open questions

- **Is the tile a PNG on this firmware?** Discovery answers it. If the *My
  Vehicle* picture turns out to be the live 3D render, this feature has no v1
  target and stops here rather than growing a mesh toolchain.
- **The replacement may not take effect.** The most serious risk, and a
  documented one: the new bytes are on the unit and read back correctly, yet the
  menu keeps showing the factory picture (reported on an F40 and on an EntryNav2
  F36, after reboot and overnight). D15 makes this a failure state with a revert
  rather than a success, and the escalation order is: every discovered candidate
  → the repository copy → the ungated bundle override. Only the first is in v1.
- **ID5 support is contested.** TurboCode lists NBT EVO ID5 and ID6; Wayglass
  states the function does not change the picture on ID5 units. v1 stays
  ID6-only, and an ID5 unit gets `incompatible` with that reason rather than a
  write whose effect nobody has evidenced.
- **LMPC and DTCs.** The rename-over is the documented safe shape, but only an
  after-change fault-code read on the real unit proves it for this firmware.
  Milestone 5 makes that explicit evidence.
- **Cache lifetime.** `appreset` may not be enough; acceptance must test a full
  power cycle too, and the result decides the wording the UI ships.
- **Firmware updates restore the factory picture.** Documented, not a failure;
  the journal keeps the recorded digests so a re-install is a preview away.
- **Body cap and timeouts.** Raising `MaxBytesReader` for one action must not
  loosen the others; the 6-second `ReadTimeout` needs a measurement, not a
  guess.
- **Privacy.** The picture is the driver's property; only its digest is
  persisted. Nothing is uploaded anywhere, and the app binds to 127.0.0.1 with
  an unguessable prefix as today.
- **Legal.** Own car only, own picture only. The code is original and MIT, in
  contrast to the PolyForm Noncommercial release bundled for the 6WA feature. If
  any method is taken from the MIT `nbt-evo-toolkit` documentation, keep the
  attribution in the references below.

## v2 candidates (explicitly deferred)

Ungated resource-bundle override (touches no stock file, and immune to the
gating that causes the D15 non-effect); writing the repository copy alongside
the live tree; **automated visual verification** — capture a frame of the *My
Vehicle* tile and compare it with the installed picture, which turns D15 from a
driver attestation into a measured check (needs a reviewed screen-capture
payload; see `Mr-Pingu/nbt-evo-screen-utility`); custom 3D vehicle model via
`.nbtcar` + `variantregistry.pbvar`; an in-app picture preview (needs `img-src
'self' data:`); in-app auto-fit replacing the separate *Prepare* action; heroes
extracted from the driver's own PSdZData for series this unit does not carry;
other assets (clock bitmaps, welcome screen, boot animation); EntryNav2 and the
directory-form hero; ID5 once its behaviour is evidenced; on-HU fault-code
reading as built-in D13 evidence; an explicit "Restart iDrive now" action;
distribution as an NBT Manager / nbtapps package.

## References

- [car1337 — Changing CAR image in NBT EVO ID6](https://car1337.com/threads/changing-car-image-in-nbt-evo-id6.186/) — community SSH procedure, picture spec, `bmw`/`bmwm` path split.
- [nbt-evo-toolkit — resource pipeline](https://github.com/vandelayautollc/nbt-evo-toolkit/blob/main/docs/resource-pipeline.md) — GID → bundle → `variantFlag` → coding; the two safe ways to change a visible asset; the worked "how do I change the car picture?" chain.
- [nbt-evo-toolkit — staging files over SSH](https://github.com/vandelayautollc/nbt-evo-toolkit/blob/main/docs/staging-files-over-ssh.md) — LMPC rename-over rule, `mount -uw`/`-ur`, `appreset`, the login-rate cap, no hash tool on the unit.
- [nbt-evo-toolkit — custom 3D vehicle models](https://github.com/vandelayautollc/nbt-evo-toolkit/tree/main/capabilities/vehicle_models) — the deferred 3D route and the last-wins registry override.
- [Wayglass NBT Tools](https://wayglass.info/nbt-tools) — in-car "Own vehicle picture" flow; 378×243 RGBA non-interlaced ≤ 4 MB; ID6 only; restore-factory behaviour.
- [BimmerGuide.de — NBT/EVO: Eigens Autobild im Display anzeigen](https://www.bimmerguide.de/nbt-evo-eigens-autobild-im-display-anzeigen) — independent German guide; the `bmw/id6l` and `bmwm/id6l` Heroes listings (including `hero_myvehicle_F22`), the 378×243/32-bit spec, the remount commands, and the note that NBT2-EVO has no `scp`.
- [davidpetric.com — NBT EVO ID6: Hacking the car image](https://davidpetric.com/2024-06-21/nbt-evo-id6-hacking-the-car-image) — third independent walkthrough of the same procedure.
- [car1337 — Changing CAR image in ENTRYNAV2](https://car1337.com/threads/changing-car-image-in-entrynav2.1066/) — the directory-form hero asset and two reports of a replacement that did not take effect (D15).
- [TurboCode — BMW Car Image Replacer](https://turbocode.shop/bmw-car-image-replacer) — the commercial feature bar: auto crop/scale/centre, automatic backup and restore, automatic reboot, wired/remote/USB, claimed ID5 + ID6 support.
- [Sq00ky/Supra-iDrive6-Android-Auto #55](https://github.com/Sq00ky/Supra-iDrive6-Android-Auto/issues/55) — HMI asset swapping in the open: `find`-based discovery, the `widgetasset` vs `assetDB` trap, per-brand trees (`mini/id6l`), read-only failures without a remount.
- [FreZZZeR/nbtevo-diag](https://github.com/FreZZZeR/nbtevo-diag) — on-head-unit fault-code reading over HSFZ/UDS without an OBD adapter (D13 evidence source).
- [Mr-Pingu/nbt-evo-screen-utility](https://github.com/Mr-Pingu/nbt-evo-screen-utility) — MIT screen streaming from the head unit over Ethernet; the before/after frame capture for D15.
- [GitHub topic `nbt-evo`](https://github.com/topics/nbt-evo) — the ~30 public repositories in this ecosystem; none replaces the vehicle picture.
- [zelnkup/bmw-carplay-cluster-navigation](https://github.com/zelnkup/bmw-carplay-cluster-navigation) — upstream of this repository's bundled 6WA release; provenance confirmation.
- [thepetric/BMW_coding](https://git.davidpetric.com/thepetric/BMW_coding) — MIT guide repo with the 378×243 template PNG (`assets/f32.png`) and the NBT `scp` binary.
- [cartechnology.co.uk](https://cartechnology.co.uk/showthread.php?tid=89759) / [bimmerfest](https://bimmerfest.com/threads/change-nbt-evo-idrive-6-lite-main-menu-car-widget.1464683) — swapping in a different factory picture and restarting via tool32.
- [Bimmerpost F87 — changing car model in iDrive](https://f87.bimmerpost.com/forums/showthread/1996566/changing-car-model-in-idrive-possible) — demand evidence: ID5/ID6 only, MGU/iDrive 7 not supported, and a paid remote-install market around it.

## Implementation record

### Code (2026-12-08, Milestones 2–4)

- **Delivered files:** `desktop-installer/vehicleimage.go` (discovery profile,
  IHDR validation, the *Prepare* conversion, state machine, preview binding,
  install/remove/recover/attest, journal), `desktop-installer/vehicleimage_test.go`
  (fake head unit that interprets the generated shell scripts), plus the wiring
  in `easy.go` (request fields, dispatch), `main.go` (`hero-prepare`,
  `hero-check`, `hero-preview`, `hero-confirm`) and `index.html` (the
  **Vehicle image** section). `cluster6wa.go`, `install.go`, `entrynav.go`,
  `carplay.go` and `native/fileops.c` are untouched.
- **Journal:** `vehicle-image-journal.json` in the same configuration directory
  as the 6WA journal, keyed by target, holding paths and digests only. A test
  asserts that neither journal can see the other's operations, so the 6WA
  restart-promotion logic is unaffected.
- **Test status:** `go test -skip TestEntryNav .` leaves only the four
  pre-existing failures that need the private staged assets
  (`TestStageEntireFullscreenBundle`, `TestStagedOnlyLockRecoveryInstallsAllApps`,
  `TestFullscreenInstallBacksUpReplacedMenus`, and the EntryNav2 archive tests);
  all twelve `TestCluster*`/`TestCarPlay*` tests still pass. The clean baseline
  was re-run with `git stash -u` and fails identically. **73 vehicle-image test
  cases pass**, including the multi-candidate transaction, its rollback, a
  mid-transaction connection drop and its recovery, preview expiry, discovery
  of an asset that lives only in `widgetasset`, and the enlargement warning.
- **HTTP smoke test (no car):** `hero-prepare` returned a 378 × 243, 8-bit,
  colour-type-6, non-interlaced PNG; `hero-check` without a head unit failed
  with the existing discovery message; an unknown JSON field was rejected.
  A 5.6 MB request body (the maximum a 4 MB picture encodes to) was read and
  answered in 0.05 s, so the server's 6-second `ReadTimeout` is not a
  constraint — the open question in Risks is closed by measurement.

### Findings that changed the design during implementation

- **`find` also returns the siblings.** `hero_myvehicle_F22.orig` and
  `hero_myvehicle_F22.new` match the same pattern as the live path. They are
  folded into their base candidate rather than treated as series `F22.ORIG`.
  That is what makes a *vanished* live path discoverable at all: the preserved
  copy is the only trace left, and it is the evidence the interrupted state and
  the recovery ladder are built on.
- **Go's PNG encoder writes colour type 2 for a fully opaque image**, which the
  head unit does not accept. *Prepare* therefore refuses a picture that fills
  the canvas with no transparency and says why, instead of emitting a file that
  would be rejected on the car. A photograph that does not fill the canvas keeps
  transparent margins and is accepted.
- **A sub-image's `Pix` is already sliced to its own origin** while keeping the
  parent's stride. The scaler normalizes to a 0-origin image first; indexing it
  as if it were whole produced a shifted crop (caught by the tests, not by
  reasoning).
- **The factory digests are recorded per path, not per operation.** One series
  can appear in two trees (`bmw/id6l` and `bmwm/id6l`) with different bytes, so
  the journal stores a `path → digest` map and every verification is per path.
- **The write transaction is two-phase, so a multi-path install cannot be
  half-applied.** Phase one stages every copy and preserves every factory
  picture; phase two renames them into place. Every guard removes *all*
  sidecars and restores the read-only mount before exiting, which is safe
  because installation is only permitted from the stock state — where by
  definition no `.orig` and no `.new` exist. A failed transaction now leaves
  the unit stock and installable instead of stranding it in a recovery state.
- **A failed operation must not look like an installation.** The state machine
  treats the newest operation that recorded both digests as the managed
  installation; a later removal, recovery, unsupported verdict *or failure*
  supersedes it. Without the failure case, a rolled-back install left the unit
  classified as `damaged` and offered recovery for a change that never
  happened. `failed` is only ever reported after the unit was proven unchanged.
- **A truncated read is refused.** The profile measures each file with `wc -c`;
  if fewer bytes arrive than the head unit reported, discovery fails instead of
  comparing a digest computed from a partial file.

### On car (pending)

- **Discovery (pending Milestone 1):** paths, brand/line/tree, series, candidate
  count and shapes, live and repository digests, firmware, fault codes before
  and after, before/after screen frames.
- **Supported baseline (pending Milestone 5):** expected BMW F22,
  `bmw/id6l/assetDB/Domains/Main/Heroes/hero_myvehicle_F22`, firmware
  `NBTevo_Y24073J` — to be confirmed on the unit, not assumed. Whether
  `appreset` is enough or a power cycle is needed is also still open.
