# Thai edition renderer — build and validation notes

Base: upstream `carplay-6wa` b33fe5a (the reviewed release) plus two changes in
`source/hud6wa_probe/hud6wa_probe.c`:

1. **`cText()` UTF-16BE fix.** The upstream builder stuffed raw UTF-8 bytes
   into the SetText frame one byte per unit (`00 E0 00 B8 00 81` for one Thai
   character), so the cluster never received a single Thai codepoint — it
   received Latin-1 mojibake and control characters, which is what produced
   the `?????` lines seen on the car. The fixed builder decodes UTF-8 and
   emits one big-endian unit per codepoint (`0E 01` for ก), keeping combining
   marks as their own units, mapping astral planes to a space (the 6WA text
   object has no surrogate pairs), and staying inside the 69-byte frame the
   `0x210` shape check allows (32 units max).
2. **`LOG_STREET_TEXT`** is compiled in: every street SetText call logs its
   payload bytes to `/tmp/carplay6wa.render.log`, so the wire encoding can be
   confirmed from the car over SSH without a capture setup.

## Validation done on host

- `tools/run_ctext_test.sh` — host build of the renderer source and wire-byte
  assertions: ASCII unchanged, Thai base characters, Thai combining marks,
  astral→space, 32-unit frame size. All pass.
- `build-thai.sh` — offline cross-build (clang armv7 + arm-none-eabi-ld +
  import stub of the head unit's libc.so.3 soname). All structural checks from
  the upstream build script pass, and the import list is cross-checked against
  the upstream release binary that is known to load on the head unit.
  `tools/make_importlib.py` and `tools/m1_1_start.S` reconstruct the two build
  helpers the original analysis repo provided.

## Not yet validated

- On-car rendering of Thai: whether this cluster generation's font contains
  U+0E00–U+0E7F and positions combining marks. NBT-AAD proved the UTF-16BE
  path renders Hangul/CJK/Cyrillic/Greek on 6WA terminals (Sq00ky
  Supra-iDrive6-Android-Auto #372, car-verified Korean on an F36); Thai was
  never car-verified by anyone. If the cluster refuses or blanks Thai, the
  renderer should fall back to a transliteration — not implemented yet.
- The packaged release in `desktop-installer/cluster6wa/release.zip` is this
  Thai edition (pinned digest in `cluster6wa.go`); `bin/SIZES` and
  `SHA256SUMS` inside the archive were regenerated for the new binary.
