# Notices

Nightline is a personal, non-commercial project. Every third-party piece below
keeps its own license text in this repository or inside the embedded release;
this file is only the index. Nothing here may be sold or distributed
commercially.

| Piece | License | Where the full text lives |
| --- | --- | --- |
| iDriveDeck desktop installer (this codebase derives from it) | MIT, © ID6 Apps contributors | `LICENSE` |
| carplay-6wa / Cluster Navigation release (embedded, unmodified except the Thai-edition renderer build) | PolyForm Noncommercial 1.0.0 | inside `desktop-installer/cluster6wa/release.zip` (`LICENSE`, `NOTICE`) |
| librghook (st1ng / nbtevo-carplay-advanced), vendored into carplay-6wa | its own terms, see vendored notice | inside the release ZIP (`source/third_party/nbtevo-carplay-advanced/`) |
| Maneuver and lane drawings (Mapbox navigation-ios, via st1ng's hudshapes) | ISC | inside the release ZIP |
| DSI/MOST client and HUDTerminal layout findings (nanaisu / NBT-AAD) | see project notice | `desktop-installer/Licenses/NBT-AAD-LICENSE.md`, `NBT-AAD-NOTICE.txt` |
| EntryNav-Apps (CallMeLewis), used by EntryNav2 builds | MIT | `desktop-installer/Licenses/LICENSE-EntryNav-Apps` |
| iDrive 6 layout measurements (Andreas Boehm) | credit | referenced in the installer footer |

The Thai-edition renderer build (`renderer/`) modifies only
`hud6wa_probe.c` of the PolyForm-licensed release and keeps the upstream
LICENSE and NOTICE intact inside the repacked archive.
