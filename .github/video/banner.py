#!/usr/bin/env python3
"""Make docs/images/banner.svg, the picture at the top of the README.

All lettering is drawn as shapes: an SVG picture on GitHub cannot bring its own font, and with
the visitor's font the words had other widths and touched the edges of the chips.

  pip install fonttools     (and the Inter font installed)
  python .github/video/banner.py
"""
import os, subprocess
from fontTools.pens.svgPathPen import SVGPathPen
from fontTools.pens.transformPen import TransformPen
from fontTools.ttLib import TTFont

FONTS = {}


def text(s, x, y, size, style, fill, spacing=0.0):
    """(svg path, width) of a line of Inter with its baseline at x, y."""
    if style not in FONTS:
        got = subprocess.check_output(["fc-match", "-f", "%{style}|%{file}", f"Inter:style={style}"], text=True).split("|")
        if style.replace(" ", "") not in got[0].replace(" ", ""):
            raise SystemExit(f"The Inter font ({style}) is not installed.")
        FONTS[style] = TTFont(got[1])
    f = FONTS[style]
    glyphs, cmap, k = f.getGlyphSet(), f.getBestCmap(), size / f["head"].unitsPerEm
    pen, at = SVGPathPen(glyphs, ntos=lambda v: f"{v:.1f}".rstrip("0").rstrip(".")), x
    for ch in s:
        g = glyphs[cmap[ord(ch)]]
        g.draw(TransformPen(pen, (k, 0, 0, -k, at, y)))
        at += g.width * k + spacing
    return f'<path fill="{fill}" d="{pen.getCommands()}"/>', at - spacing - x


ICONS = {  # 24 x 24 line icons, as in the dashboard
    "ram": '<rect x="3" y="7" width="18" height="10" rx="1.5"/><path d="M7 7V4M12 7V4M17 7V4M7 20v-3M12 20v-3M17 20v-3"/>',
    "box": '<path d="M12 3l8 4.5v9L12 21l-8-4.5v-9z"/><path d="M4 7.5l8 4.5 8-4.5M12 12v9"/>',
    "vm": '<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/>',
    "dog": '<path d="M12 3l7.5 3v5.5c0 4.6-3.2 8-7.5 9.5-4.3-1.500-7.500-4.900-7.500-9.500V6z"/><path d="M8 12h2l1.500-3 2 5 1-2H16"/>',
    "share": '<circle cx="6" cy="12" r="2.600"/><circle cx="18" cy="6" r="2.600"/><circle cx="18" cy="18" r="2.600"/><path d="M8.400 10.900l7.200-3.700M8.400 13.100l7.200 3.700"/>',
    "disk": '<rect x="3" y="4" width="18" height="16" rx="2.500"/><path d="M3 14h18M7 17h.01M11 17h.01"/>'}


def chip(x, y, label, icon, color):
    pad, size, gap, h = 14, 18, 9, 36
    t, w = text(label, x + pad + size + gap, y + h / 2 + 5.5, 15.5, "SemiBold", "#d6e7f7")
    width = pad + size + gap + w + pad + 2
    return (f'<rect x="{x}" y="{y}" width="{width:.1f}" height="{h}" rx="{h / 2}" fill="#0f2236" stroke="#2c4763" stroke-width="1.2"/>'
            f'<g transform="translate({x + pad} {y + (h - size) / 2}) scale({size / 24})" fill="none" stroke="{color}" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round">{ICONS[icon]}</g>{t}'), width


def node(x, y, color, a, b, w=112):
    return (f'<rect x="{x}" y="{y - 24}" width="{w}" height="48" rx="10" fill="#15253a" stroke="#2f4a66"/><rect x="{x + 14}" y="{y - 11}" width="22" height="22" rx="6" fill="{color}"/>'
            f'<rect x="{x + 46}" y="{y - 9}" width="{a}" height="7" rx="3.5" fill="#cfe3f5"/><rect x="{x + 46}" y="{y + 4}" width="{b}" height="5" rx="2.5" fill="#6f87a3"/>')


def wire(x1, y1, x2, y2, color):
    m = (x1 + x2) / 2
    ring = lambda x, y, c: f'<circle cx="{x}" cy="{y}" r="4.500" fill="#0c1622" stroke="{c}" stroke-width="2"/>'
    return f'<path d="M{x1} {y1}C{m} {y1} {m} {y2} {x2} {y2}" fill="none" stroke="{color}" stroke-width="2.200"/>', ring(x1, y1, color) + ring(x2, y2, "#7f95ad")


chips = []
for y, row in ((262, [("Diskless Alpine", "ram", "#69d3a0"), ("Docker", "box", "#73c8fa"), ("VMs", "vm", "#b58cff")]),
               (308, [("Watchdog", "dog", "#f4c775"), ("SMB shares", "share", "#ff8f7a"), ("Disks", "disk", "#8fe3c0")])):
    x = 274
    for c in row:
        s, w = chip(x, y, *c)
        chips.append(s); x = round(x + w + 10, 1)
wires = [wire(832, 122, 922, 76, "#3fbf85"), wire(832, 122, 922, 192, "#ef6a55"), wire(1034, 192, 1112, 192, "#7f95ad"), wire(1034, 76, 1112, 76, "#7f95ad"), wire(832, 316, 922, 316, "#5fa8e0")]
nodes = [node(720, 122, "#2b7bd6", 50, 34), node(922, 76, "#d6892b", 50, 30), node(922, 192, "#d9662b", 44, 34), node(1112, 192, "#2b9bb0", 48, 32), node(1112, 76, "#8b5cf6", 42, 28),
         node(720, 316, "#3fbf85", 46, 28), node(922, 316, "#2b9bb0", 50, 32)]
title, _ = text("Valkyrie", 268, 186, 90, "ExtraBold", "url(#title)", -2.4)
tag, _ = text("Your home server, in one beautiful dashboard.", 274, 232, 25, "Medium", "#9fc3e2", -0.2)
V = "M23 28h28l23 65 23-65h28l-37 98h-28Z"
svg = f'''<svg xmlns="http://www.w3.org/2000/svg" width="1280" height="400" viewBox="0 0 1280 400" role="img" aria-label="Valkyrie: your home server, in one beautiful dashboard">
<defs>
<linearGradient id="bg" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#070c14"/><stop offset=".55" stop-color="#0d1a2b"/><stop offset="1" stop-color="#132a44"/></linearGradient>
<radialGradient id="gl" cx=".2" cy=".45" r=".45"><stop offset="0" stop-color="#73c8fa" stop-opacity=".3"/><stop offset="1" stop-color="#73c8fa" stop-opacity="0"/></radialGradient>
<radialGradient id="gr" cx=".85" cy=".2" r=".5"><stop offset="0" stop-color="#b58cff" stop-opacity=".22"/><stop offset="1" stop-color="#b58cff" stop-opacity="0"/></radialGradient>
<linearGradient id="mark" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#a6e1ff"/><stop offset="1" stop-color="#4aa8e8"/></linearGradient>
<linearGradient id="title" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#fff"/><stop offset="1" stop-color="#bfe8ff"/></linearGradient>
<pattern id="dots" width="26" height="26" patternUnits="userSpaceOnUse"><circle cx="2" cy="2" r="1.1" fill="#8fb4d6" fill-opacity=".13"/></pattern>
<filter id="soft" x="-50%" y="-50%" width="200%" height="200%"><feGaussianBlur stdDeviation="14"/></filter>
</defs>
{"".join(f'<rect width="1280" height="400" rx="22" fill="url(#{i})"/>' for i in ("bg", "dots", "gl", "gr"))}
<g opacity=".9">{"".join(w for w, _ in wires)}{"".join(nodes)}{"".join(r for _, r in wires)}</g>
<g transform="translate(86 104)"><rect width="148" height="148" rx="34" fill="#131d2a" stroke="#2c4763" stroke-width="2"/><path d="{V}" fill="#73c8fa" filter="url(#soft)" opacity=".6"/><path d="{V}" fill="url(#mark)"/></g>
{title}
{tag}
{"".join(chips)}
</svg>
'''
out = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "docs", "images", "banner.svg")
open(out, "w").write(svg)
print("wrote", os.path.normpath(out), len(svg) // 1024, "KB")
