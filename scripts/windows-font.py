#!/usr/bin/env python3
"""Make windows/Twemoji.ttf, the emoji font of the Windows client, from the
Twemoji.ttf of a https://github.com/10ta/twemoji-color-font release.
twemoji-update.sh runs it for every new one. Needs fontTools.

- The font is marked bold. Outbound names are semibold, and for a font that is
  only regular DirectWrite thickens every color layer, which blurs small flags.
- The space goes: WinUI takes the space after an emoji from the emoji's font,
  where it is as wide as an emoji. Digits, # and * stay for the keycaps; the
  text font, listed first, draws them everywhere else.

Nobody looks at the new font before it ships, so it fails, and leaves the
target alone, when the client could not use the font as it uses the old one.

usage: scripts/windows-font.py Twemoji.ttf windows/Twemoji.ttf
"""
import os
import sys
from fontTools.ttLib import TTFont

source, target = sys.argv[1:]


def color_flags(font):
    """The flags (KR) that combine into a glyph with color layers."""
    letters = {glyph: chr(code - 0x1F1E6 + 65) for code, glyph in font.getBestCmap().items() if 0x1F1E6 <= code <= 0x1F1FF}
    layers, flags = font["COLR"].ColorLayers, set()
    for lookup in font["GSUB"].table.LookupList.Lookup:
        for subtable in lookup.SubTable:
            subtable = getattr(subtable, "ExtSubTable", subtable)
            for first, ligatures in getattr(subtable, "ligatures", {}).items():
                for ligature in ligatures:
                    if first in letters and len(ligature.Component) == 1 and ligature.Component[0] in letters and layers.get(ligature.LigGlyph):
                        flags.add(letters[first] + letters[ligature.Component[0]])
    return flags


def check(good, problem):
    if not good:
        sys.exit(f"windows-font: {problem}")


font = TTFont(source, recalcTimestamp=False)
check(font["name"].getDebugName(1) == "Twemoji", "the family is not Twemoji, the name windows-update.sh uses")
check("COLR" in font and font["COLR"].version == 0, "no COLRv0 colors, the only ones the client is known to draw")
height = (font["hhea"].ascent - font["hhea"].descent + font["hhea"].lineGap) / font["head"].unitsPerEm
check(height < 1.33, f"lines of {height:.2f} em are higher than Segoe UI's")
for table in font["cmap"].tables:
    table.cmap.pop(0x20, None)
font["OS/2"].usWeightClass = 700
font["OS/2"].fsSelection = font["OS/2"].fsSelection & ~(1 << 6) | 1 << 5  # not regular, bold
font["head"].macStyle |= 1
names = {2: "Bold", 4: "Twemoji Bold", 6: "Twemoji-Bold"}
for record in font["name"].names:
    if record.nameID in names:
        record.string = names[record.nameID]
font["post"].formatType = 3.0  # no glyph names
font.save(target + ".new")

new = TTFont(target + ".new")
check({"US", "KR", "HK", "JP"} <= color_flags(new), "flags are missing")
if os.path.exists(target):
    old = TTFont(target)
    lost = sorted(hex(code) for code in old.getBestCmap().keys() - new.getBestCmap().keys())
    check(not lost, f"emoji of the old font are missing: {lost[:20]}")
    lost = sorted(color_flags(old) - color_flags(new))
    check(not lost, f"flags of the old font are missing: {lost}")
os.replace(target + ".new", target)
print(f"windows-font: {len(new.getBestCmap())} characters, {len(color_flags(new))} flags")
