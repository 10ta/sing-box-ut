#!/usr/bin/env python3
"""Make windows/Twemoji.ttf, the emoji font of the Windows client, from the
Twemoji.ttf of a https://github.com/10ta/twemoji-color-font release. Run it by
hand for a new version and commit the result. Needs fontTools.

- The font is marked bold. Outbound names are semibold, and for a font that is
  only regular DirectWrite thickens every color layer, which blurs small flags.
- The space goes: WinUI takes the space after an emoji from the emoji's font,
  where it is as wide as an emoji. Digits, # and * stay for the keycaps; the
  text font, listed first, draws them everywhere else.

usage: scripts/windows-font.py Twemoji.ttf windows/Twemoji.ttf
"""
import sys
from fontTools.ttLib import TTFont

source, target = sys.argv[1:]
font = TTFont(source, recalcTimestamp=False)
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
font.save(target)
