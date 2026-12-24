#!/usr/bin/env python3
# Copyright 2026 The quay-virtual-repos authors
# SPDX-License-Identifier: Apache-2.0

"""Draws every diagram in docs/diagrams/ as a standalone SVG.

    python3 docs/diagrams/diagrams.py        (or: make diagrams)

Standard library only. The output is plain SVG with no scripts, no external
fonts and no CSS variables, and it carries its own dark background, so it
renders the same on GitHub in light and dark mode, in a browser and in a PDF.

One visual system for all diagrams: glass cards on a near-black canvas. Every
surface is a soft gradient with a light top edge. Purple, with a glow, marks
the main path; cyan is the secondary path, blue is success, pink is
failure. Thin rounded connectors carry pill tags.

Diagrams are written on a 1040-wide grid and scaled by SX and SY when drawn,
so there is air around every card. The script checks its own layout: it
prints a warning when a tag or a card overlaps a card, when a connector runs
through a card, and when text does not fit its card.
"""
import os
import sys
from xml.sax.saxutils import escape

W = 1040                      # width of the layout grid
SX, SY, FS = 1.16, 1.26, 1.1  # horizontal and vertical spread, font scale
SANS = "Poppins, 'SF Pro Rounded', 'Nunito Sans', Inter, -apple-system, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, sans-serif"
MONO = "'JetBrains Mono', ui-monospace, SFMono-Regular, Menlo, Consolas, 'DejaVu Sans Mono', monospace"

BG, PANEL, PAPER, CARD = "#09090E", "#101016", "#1A1A22", "#14141A"
PURPLE, CYAN, BLUE, PINK, GREY = "#B197FC", "#5CCFE6", "#86A3FF", "#FF7A9C", "#4A4A5A"
LINE, LINE2 = "#22222C", "#30303C"
TEXT, TEXT2, TEXT3 = "#F5F5FA", "#A9A9B8", "#737383"
CODE = "#8EE3F2"
INK = "#0B0B12"     # text on a filled accent
# Tone names describe the role; "teal" is the main path and is drawn as the glowing purple card.
TONES = {
    "plain":  dict(fg=TEXT,      stroke=GREY,   fill=PAPER),
    "teal":   dict(fg="#CDBBFF", stroke=PURPLE, fill=PAPER),   # main path
    "violet": dict(fg="#8EE3F2", stroke=CYAN,   fill=PAPER),   # secondary path
    "green":  dict(fg="#B4C6FF", stroke=BLUE,   fill=PAPER),   # success
    "red":    dict(fg="#FFA3B8", stroke=PINK,   fill=PAPER),   # failure
    "grey":   dict(fg=TEXT2,     stroke="#8A8A99", fill=PAPER),
}
# light and deep ends of each accent gradient
GRADS = {
    "teal":   ("#CBB8FF", "#8E6CF0"),
    "violet": ("#9BE8F5", "#3FB5D3"),
    "green":  ("#B4C6FF", "#6C8CFF"),
    "red":    ("#FFB1C3", "#F0527A"),
    "grey":   ("#3A3A47", "#272731"),
    "plain":  ("#565666", "#3A3A47"),
}
FIG = {}


def tw(s, size=13, mono=False, bold=False):
    """Estimated text width in px as drawn. Errs on the wide side."""
    size *= FS
    if mono:
        return len(s) * size * 0.61
    w = 0.0
    for ch in s:
        if ch in "iljI.,:;'|!":
            w += 0.29
        elif ch in "ftr()[]{}/\\-":
            w += 0.37
        elif ch in "mwMW@":
            w += 0.88
        elif ch.isupper():
            w += 0.69
        elif ch.isdigit():
            w += 0.58
        elif ch == " ":
            w += 0.30
        else:
            w += 0.56
    return w * size * (1.07 if bold else 1.0)


def wrap(s, maxw, size=13, mono=False):
    lines, cur = [], ""
    for word in s.split(" "):
        trial = word if not cur else cur + " " + word
        if tw(trial, size, mono) <= maxw or not cur:
            cur = trial
        else:
            lines.append(cur)
            cur = word
    if cur:
        lines.append(cur)
    return lines


def rounded(pts, r=12):
    """An SVG path through pts with rounded corners."""
    d = [f"M{pts[0][0]:.1f},{pts[0][1]:.1f}"]
    for i in range(1, len(pts) - 1):
        (x0, y0), (x1, y1), (x2, y2) = pts[i - 1], pts[i], pts[i + 1]
        l1 = ((x1 - x0) ** 2 + (y1 - y0) ** 2) ** .5
        l2 = ((x2 - x1) ** 2 + (y2 - y1) ** 2) ** .5
        rr = min(r, l1 / 2, l2 / 2)
        if rr < 1:
            d.append(f"L{x1:.1f},{y1:.1f}")
            continue
        ax, ay = x1 - (x1 - x0) / l1 * rr, y1 - (y1 - y0) / l1 * rr
        bx, by = x1 + (x2 - x1) / l2 * rr, y1 + (y2 - y1) / l2 * rr
        d.append(f"L{ax:.1f},{ay:.1f} Q{x1:.1f},{y1:.1f} {bx:.1f},{by:.1f}")
    d.append(f"L{pts[-1][0]:.1f},{pts[-1][1]:.1f}")
    return " ".join(d)


def _hit(a, b, pad=0):
    return a[0] < b[2] + pad and b[0] < a[2] + pad and a[1] < b[3] + pad and b[1] < a[3] + pad


def _seg_hits(p, q, box):
    """True if the straight segment p-q (horizontal or vertical) crosses the inside of box."""
    x0, y0, x1, y1 = box[0] + 3, box[1] + 3, box[2] - 3, box[3] - 3
    ax, bx = sorted((p[0], q[0]))
    ay, by = sorted((p[1], q[1]))
    return ax < x1 and bx > x0 and ay < y1 and by > y0


class Doc:
    def __init__(self, name, eyebrow, title, subtitle, h):
        self.name, self.eyebrow, self.title, self.subtitle, self.h = name, eyebrow, title, subtitle, h
        self.el, self.markers = [], {}
        self.cards, self.tags, self.wires, self.warnings = [], [], [], []

    # grid to pixels
    @staticmethod
    def X(v):
        return v * SX

    @staticmethod
    def Y(v):
        return v * SY

    def add(self, s):
        self.el.append(s)

    # --- raw primitives (pixels) -----------------------------------------------
    def _rect(self, x, y, w, h, fill=PAPER, stroke=LINE2, rx=10, sw=1, extra=""):
        st = f' stroke="{stroke}" stroke-width="{sw:g}"' if stroke else ""
        self.add(f'<rect x="{x:.1f}" y="{y:.1f}" width="{w:.1f}" height="{h:.1f}" rx="{rx:g}" fill="{fill}"{st}{extra}/>')

    def _text(self, x, y, s, size=13, fill=TEXT, weight=400, anchor="start", mono=False, spacing=None):
        cls = "m" if mono else "s"
        extra = f' text-anchor="{anchor}"' if anchor != "start" else ""
        if weight != 400:
            extra += f' font-weight="{min(weight, 600) if not mono else weight}"'
        if spacing:
            extra += f' letter-spacing="{spacing:g}"'
        self.add(f'<text class="{cls}" x="{x:.1f}" y="{y:.1f}" font-size="{size * FS:.2f}" fill="{fill}"{extra}>{escape(s)}</text>')

    def _tag(self, cx, cy, s, tone="grey", size=10):
        """A pill tag centred on (cx, cy)."""
        w, h = tw(s, size, bold=True) + 22, 22
        x0 = cx - w / 2
        ink = "#DADAE4" if tone == "grey" else INK
        edge = ' stroke="#FFFFFF" stroke-opacity=".10" stroke-width="1"' if tone == "grey" else ""
        self.add(f'<rect x="{x0:.1f}" y="{cy - h / 2:.1f}" width="{w:.1f}" height="{h}" rx="{h / 2}" fill="url(#g-{tone})"{edge}/>')
        self._text(cx, cy + size * FS * .36, s, size, ink, 600, "middle")
        self.tags.append((s, (x0, cy - h / 2, x0 + w, cy + h / 2)))

    def _card(self, x, y, w, h, tone, name=None):
        """A glass card. The main path glows purple; other tones are tinted with their colour."""
        rx = min(14, h / 3)
        geo = f'x="{x:.1f}" y="{y:.1f}" width="{w:.1f}" height="{h:.1f}" rx="{rx:g}"'
        if tone == "teal":
            self.add(f'<rect x="{x + 8:.1f}" y="{y + 12:.1f}" width="{w - 16:.1f}" height="{h - 6:.1f}" rx="{rx:g}" '
                     f'fill="#8E6CF0" opacity=".45" filter="url(#glow)"/>')
            self.add(f'<rect {geo} fill="url(#hero)"/>')
            self.add(f'<rect {geo} fill="url(#sheen)" stroke="url(#edge)" stroke-width="1.2"/>')
        else:
            if tone != "plain":
                self.add(f'<rect x="{x + 10:.1f}" y="{y + 14:.1f}" width="{w - 20:.1f}" height="{h - 10:.1f}" rx="{rx:g}" '
                         f'fill="{TONES[tone]["stroke"]}" opacity=".16" filter="url(#glow)"/>')
            self.add(f'<rect {geo} fill="url(#glass)"/>')
            if tone != "plain":
                self.add(f'<rect {geo} fill="url(#t-{tone})" stroke="url(#e-{tone})" stroke-width="1.2"/>')
            else:
                self.add(f'<rect {geo} fill="url(#sheen2)" stroke="url(#edge2)" stroke-width="1"/>')
        if name is not None:
            self.cards.append((name, (x, y, x + w, y + h)))

    def _icon(self, cx, cy, tone, kind="grid", hero=False):
        """A round icon: a 2x2 grid for a component, stacked rows for a registry."""
        if hero:
            fill, ink = "#FFFFFF", "#7C55E8"
        elif tone == "plain":
            fill, ink = "url(#g-grey)", "#C3C3D0"
        else:
            fill, ink = f"url(#g-{tone})", INK
        self.add(f'<circle cx="{cx:.1f}" cy="{cy:.1f}" r="12" fill="{fill}"/>')
        if kind == "grid":
            for dx, dy in ((-5, -5), (.9, -5), (-5, .9), (.9, .9)):
                self.add(f'<rect x="{cx + dx:.1f}" y="{cy + dy:.1f}" width="4.1" height="4.1" rx="1.1" fill="{ink}"/>')
        else:
            for dy in (-5.4, -1.4, 2.6):
                self.add(f'<rect x="{cx - 5.5:.1f}" y="{cy + dy:.1f}" width="11" height="2.8" rx="1.4" fill="{ink}"/>')

    def _fits(self, name, bottom, limit, widest, room):
        if bottom > limit + .5:
            self.warnings.append(f"text runs {bottom - limit:.0f}px below the card '{name}'")
        if widest > room + .5:
            self.warnings.append(f"text is {widest - room:.0f}px too wide for the card '{name}'")

    # --- public, on the layout grid --------------------------------------------
    def rect(self, x, y, w, h, fill=PAPER, stroke=LINE2, rx=10, sw=1, dash=None):
        self._rect(self.X(x), self.Y(y), w * SX, h * SY, fill, stroke, rx, sw)

    def text(self, x, y, s, size=13, fill=TEXT, weight=400, anchor="start", mono=False, spacing=None, cls=None):
        self._text(self.X(x), self.Y(y), s, size, fill, weight, anchor, mono, spacing)

    def caps(self, x, y, s, fill=None, size=9, anchor="start"):
        """A tiny spaced capital label."""
        self._text(self.X(x), self.Y(y), s.upper(), size - .5, fill or TEXT3, 500, anchor, spacing=1.1)

    def badge(self, cx, cy, n, tone="teal", r=11):
        """A filled circle with a number."""
        cx, cy = self.X(cx), self.Y(cy)
        t = tone if tone != "plain" else "grey"
        self.add(f'<circle cx="{cx:.1f}" cy="{cy:.1f}" r="{r:g}" fill="url(#g-{t})"/>')
        self._text(cx, cy + r * .36, str(int(n)), r / FS, TEXT if tone == "plain" else INK, 600, "middle")

    def dot(self, cx, cy, tone="teal", r=3.5):
        self.add(f'<circle cx="{self.X(cx):.1f}" cy="{self.Y(cy):.1f}" r="{r:g}" fill="url(#g-{tone})"/>')

    def _frame(self, x, y, w, h, tone, name=None):
        self._card(self.X(x), self.Y(y), w * SX, h * SY, tone, name or f"card at {x:g},{y:g}")

    def titled(self, x, y, w, h, title, tone="plain", size=13.5):
        """A card that holds one centred title."""
        x, y, w, h = self.X(x), self.Y(y), w * SX, h * SY
        self._card(x, y, w, h, tone, title)
        self._text(x + w / 2, y + h / 2 + size * FS * .36, title, size, TEXT, 600, "middle")
        self._fits(title, 0, 1, tw(title, size, bold=True), w - 24)

    def arrow(self, pts, tone="grey", dash=False, sw=1.6, label=None, lpos=None, lanchor="middle", both=False):
        """A connector with rounded corners. Its tag is placed on the longest clear stretch of the line."""
        pts = [(self.X(x), self.Y(y)) for x, y in pts]
        col = TONES[tone]["stroke"]
        mid = f"a-{tone}"
        self.markers[mid] = col
        d = ' stroke-dasharray="3 6"' if dash else ""
        ms = f' marker-start="url(#{mid})"' if both else ""
        self.add(f'<path d="{rounded(pts)}" fill="none" stroke="{col}" stroke-width="{sw:g}" '
                 f'stroke-linejoin="round" stroke-linecap="round"{d} marker-end="url(#{mid})"{ms}/>')
        segs = [(pts[i], pts[i + 1]) for i in range(len(pts) - 1)]
        length = sum(((q[0] - p[0]) ** 2 + (q[1] - p[1]) ** 2) ** .5 for p, q in segs)
        if not both and length >= 34:
            x0, y0 = pts[0]
            self.add(f'<circle cx="{x0:.1f}" cy="{y0:.1f}" r="3.6" fill="{BG}" stroke="{col}" stroke-width="1.6"/>')
        self.wires.append((label or "connector", pts))
        if label:
            self._place_tag(label, tone, segs)

    def _place_tag(self, label, tone, segs):
        lw, lh = tw(label, 10, bold=True) + 22, 22
        cands = []
        for i, (p, q) in enumerate(segs):
            ln = abs(q[0] - p[0]) + abs(q[1] - p[1])
            head = 20 if i == len(segs) - 1 else 0          # keep clear of the arrow head
            tail = 12 if i == 0 else 0                      # and of the start ring
            horiz = abs(q[1] - p[1]) < 1
            need = (lw if horiz else lh) + head + tail + 16
            # centre of the free part of the segment
            f0, f1 = tail / max(ln, 1), 1 - head / max(ln, 1)
            t = (f0 + f1) / 2
            cx, cy = p[0] + (q[0] - p[0]) * t, p[1] + (q[1] - p[1]) * t
            cands.append((ln >= need, ln, cx, cy))
        cands.sort(key=lambda c: (not c[0], -c[1]))
        best = None
        for fits, ln, cx, cy in cands:
            box = (cx - lw / 2, cy - lh / 2, cx + lw / 2, cy + lh / 2)
            clear = not any(_hit(box, c[1], 4) for c in self.cards) and not any(_hit(box, t[1], 4) for t in self.tags)
            if fits and clear:
                best = (cx, cy)
                break
        if best is None:
            fits, ln, cx, cy = cands[0]
            best = (cx, cy)
            if not fits:
                self.warnings.append(f"tag '{label}' is longer than the line it sits on")
        self._tag(best[0], best[1], label, tone)

    def label(self, x, y, s, tone="grey", anchor="middle", size=10):
        self._tag(self.X(x), self.Y(y), s, tone, size)

    # --- components ---------------------------------------------------------
    def node(self, x, y, w, h, title, lines=(), tone="plain", mono=None, badge=None, kind=None, cube=True):
        """A card: tiny capital label, title, body lines, a mono line and a round icon."""
        gx, gy = x, y
        x, y, w, h = self.X(x), self.Y(y), w * SX, h * SY
        t = TONES[tone]
        hero = tone == "teal"
        self._card(x, y, w, h, tone, title)
        pad = 20
        icon = h >= 76 and cube and w >= 176
        if icon:
            self._icon(x + w - 30, y + 30, tone, "grid", hero)
        widest = 0
        if not kind and not lines and not mono:
            self._text(x + pad, y + h / 2 + 14 * FS * .36, title, 14, TEXT, 600)
            self._fits(title, 0, 1, tw(title, 14, bold=True), w - 2 * pad)
            return
        ty = y + 36
        if kind:
            self.caps(gx + pad / SX, (y + 33) / SY, kind, "#DCCBFF" if hero else (t["fg"] if tone != "plain" else TEXT3))
            widest = max(widest, tw(kind.upper(), 8.5) * 1.22 + (30 if icon else 0))
            ty = y + 58
        self._text(x + pad, ty, title, 14, TEXT, 600)
        widest = max(widest, tw(title, 14, bold=True) + (30 if icon and not kind else 0))
        ty += 22
        for ln in lines:
            for part in wrap(ln, w - 2 * pad, 11.5):
                self._text(x + pad, ty, part, 11.5, "#E6DEF8" if hero else TEXT2)
                widest = max(widest, tw(part, 11.5))
                ty += 18
        if mono:
            ty += 2
            for part in ([mono] if isinstance(mono, str) else mono):
                self._text(x + pad, ty, part, 10.5, "#F3ECFF" if hero else (t["fg"] if tone != "plain" else CODE), 500, mono=True)
                widest = max(widest, tw(part, 10.5, mono=True))
                ty += 17
        self._fits(title, ty - 18 + 4, y + h - 12, widest, w - 2 * pad)
        if badge is not None:
            self.badge(gx, gy, badge, tone if tone != "plain" else "teal")

    def store(self, x, y, w, h, title, lines=(), tone="plain", mono=None):
        """A registry: a glass card with a coloured bar, a rows icon, its name and faint content rows.
        Returns (left, right, mid_y, top, bottom) on the layout grid, for arrows."""
        x, y, w, h = self.X(x), self.Y(y), w * SX, h * SY
        t = TONES[tone]
        rx, bar, pad = 14, 6, 20
        geo = f'x="{x:.1f}" y="{y:.1f}" width="{w:.1f}" height="{h:.1f}" rx="{rx}"'
        body = (f'M{x:.1f},{y + bar:.1f} H{x + w:.1f} V{y + h - rx:.1f} a{rx},{rx} 0 0 1 {-rx},{rx} H{x + rx:.1f} '
                f'a{rx},{rx} 0 0 1 {-rx},{-rx} Z')
        if tone != "plain":
            self.add(f'<rect x="{x + 10:.1f}" y="{y + 14:.1f}" width="{w - 20:.1f}" height="{h - 10:.1f}" rx="{rx}" '
                     f'fill="{t["stroke"]}" opacity=".16" filter="url(#glow)"/>')
        self.add(f'<rect {geo} fill="url(#b-{tone})"/>')
        self.add(f'<path d="{body}" fill="url(#glass)"/>')
        self.add(f'<path d="{body}" fill="url(#{"t-" + tone if tone != "plain" else "sheen2"})"/>')
        self.add(f'<rect {geo} fill="none" stroke="url(#edge2)" stroke-width="1"/>')
        self.add(f'<circle cx="{x + w / 2:.1f}" cy="{y + bar / 2:.1f}" r="7" fill="url(#g-{tone})" stroke="{BG}" stroke-width="2.2"/>')
        self.cards.append((title, (x, y - 7, x + w, y + h)))
        self._icon(x + pad + 12, y + 40, tone, "rows")
        self._text(x + pad + 34, y + 45, title, 13.5, TEXT, 600)
        widest = tw(title, 13.5, bold=True) + 34
        ty = y + 72
        for ln in lines:
            self._text(x + pad, ty, ln, 11.5, TEXT2)
            widest = max(widest, tw(ln, 11.5))
            ty += 18
        if mono:
            self._text(x + pad, ty + 1, mono, 10.5, t["fg"] if tone != "plain" else CODE, 500, mono=True)
            widest = max(widest, tw(mono, 10.5, mono=True))
            ty += 18
        self._fits(title, ty - 18 + 4, y + h - 12, widest, w - 2 * pad)
        widths = (.62, .44, .54, .36)
        i = 0
        ty += 2
        while ty + 6 <= y + h - 16 and i < 4:        # faint rows: the repositories it holds
            self.add(f'<rect x="{x + pad:.1f}" y="{ty:.1f}" width="{(w - 2 * pad) * widths[i]:.1f}" height="5" rx="2.5" fill="#FFFFFF" opacity=".07"/>')
            self.add(f'<rect x="{x + w - pad - 24:.1f}" y="{ty:.1f}" width="24" height="5" rx="2.5" fill="#FFFFFF" opacity=".045"/>')
            ty += 14
            i += 1
        return ((x - 6) / SX, (x + w + 6) / SX, (y + h / 2) / SY, (y - 12) / SY, (y + h + 4) / SY)

    def group(self, x, y, w, h, title, tone="grey", tab=18):
        """A zone: a darker glass panel with a pill label on its top edge."""
        x, y, w, h = self.X(x), self.Y(y), w * SX, h * SY
        self.add(f'<rect x="{x:.1f}" y="{y:.1f}" width="{w:.1f}" height="{h:.1f}" rx="22" fill="url(#panel)" '
                 f'stroke="url(#edge2)" stroke-width="1"/>')
        lw = tw(title, 10.5, bold=True) + 28
        ink = "#DADAE4" if tone == "grey" else INK
        edge = ' stroke="#FFFFFF" stroke-opacity=".10" stroke-width="1"' if tone == "grey" else ""
        tx = x + tab * SX
        self.add(f'<rect x="{tx:.1f}" y="{y - 12:.1f}" width="{lw:.1f}" height="24" rx="12" fill="url(#g-{tone})"{edge}/>')
        self._text(tx + lw / 2, y + 10.5 * FS * .36, title, 10.5, ink, 600, "middle")
        self.tags.append((title, (tx, y - 12, tx + lw, y + 12)))

    def chip(self, x, y, s, tone="grey", mono=True, size=10.5, text=None):
        """A small outlined pill, with an optional description beside it. Returns its width on the grid."""
        x, y = self.X(x), self.Y(y)
        t = TONES[tone]
        w, h = tw(s, size, mono) + 24, 24
        self.add(f'<rect x="{x:.1f}" y="{y:.1f}" width="{w:.1f}" height="{h}" rx="{h / 2}" fill="url(#t-{tone})" '
                 f'stroke="url(#e-{tone})" stroke-width="1.2"/>')
        self._text(x + w / 2, y + h / 2 + size * FS * .36, s, size, t["fg"], 600, "middle", mono)
        if text:
            self._text(x + w + 12, y + h / 2 + 11 * FS * .36, text, 11, TEXT2)
        return w / SX

    def note(self, x, y, head, body, w, tone="teal"):
        """A short header with a coloured dot over a wrapped sentence."""
        x, y, w = self.X(x), self.Y(y), w * SX
        self.add(f'<line x1="{x:.1f}" y1="{y - 18:.1f}" x2="{x + w:.1f}" y2="{y - 18:.1f}" stroke="{LINE}" stroke-width="1"/>')
        self.add(f'<circle cx="{x + 5:.1f}" cy="{y + 1:.1f}" r="4.5" fill="url(#g-{tone})"/>')
        self._text(x + 18, y + 12.5 * FS * .36 + 1, head, 12.5, TEXT, 600)
        yy = y + 27
        for ln in wrap(body, w, 11.5):
            self._text(x, yy, ln, 11.5, TEXT2)
            yy += 19

    # --- checks -------------------------------------------------------------
    def check(self):
        out = list(self.warnings)
        for i, (a, ba) in enumerate(self.cards):
            for b, bb in self.cards[i + 1:]:
                if _hit(ba, bb, -1):
                    out.append(f"cards overlap: '{a}' and '{b}'")
        for s, bt in self.tags:
            for c, bc in self.cards:
                if _hit(bt, bc, 2):
                    out.append(f"tag '{s}' overlaps the card '{c}'")
        for i, (a, ba) in enumerate(self.tags):
            for b, bb in self.tags[i + 1:]:
                if _hit(ba, bb, 2):
                    out.append(f"tags overlap: '{a}' and '{b}'")
        for name, pts in self.wires:
            ends = (pts[0], pts[-1])
            for c, bc in self.cards:
                grown = (bc[0] - 8, bc[1] - 8, bc[2] + 8, bc[3] + 8)
                if any(grown[0] <= ex <= grown[2] and grown[1] <= ey <= grown[3] for ex, ey in ends):
                    continue
                if any(_seg_hits(pts[k], pts[k + 1], bc) for k in range(len(pts) - 1)):
                    out.append(f"connector '{name}' runs through the card '{c}'")
            for s, bt in self.tags:
                if s == name:
                    continue
                if any(_seg_hits(pts[k], pts[k + 1], bt) for k in range(len(pts) - 1)):
                    out.append(f"connector '{name}' runs through the tag '{s}'")
        return out

    # --- output -------------------------------------------------------------
    def render(self):
        w, h = round(W * SX), round(self.h * SY)
        m = 40 * SX
        fig = FIG.setdefault(self.name, len(FIG) + 1)
        o = [
            f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {w} {h}" width="{w}" height="{h}" role="img" '
            f'aria-labelledby="t d">',
            f'<title id="t">{escape(self.title)}</title>',
            f'<desc id="d">{escape(self.subtitle)}</desc>',
            "<defs>",
            f"<style>.s{{font-family:{SANS}}}.m{{font-family:{MONO}}}</style>",
            # surfaces
            '<linearGradient id="glass" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#272732"/>'
            '<stop offset=".5" stop-color="#1B1B24"/><stop offset="1" stop-color="#14141B"/></linearGradient>',
            '<linearGradient id="panel" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#17171F"/>'
            '<stop offset="1" stop-color="#0D0D13"/></linearGradient>',
            '<linearGradient id="hero" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#9B74F5"/>'
            '<stop offset=".5" stop-color="#6C44D8"/><stop offset="1" stop-color="#33215F"/></linearGradient>',
            '<linearGradient id="sheen" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#FFFFFF" stop-opacity=".20"/>'
            '<stop offset=".55" stop-color="#FFFFFF" stop-opacity="0"/></linearGradient>',
            '<linearGradient id="sheen2" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="#FFFFFF" stop-opacity=".055"/>'
            '<stop offset=".6" stop-color="#FFFFFF" stop-opacity="0"/></linearGradient>',
            '<linearGradient id="edge" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#FFFFFF" stop-opacity=".55"/>'
            '<stop offset=".5" stop-color="#FFFFFF" stop-opacity=".10"/><stop offset="1" stop-color="#FFFFFF" stop-opacity=".02"/></linearGradient>',
            '<linearGradient id="edge2" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#FFFFFF" stop-opacity=".20"/>'
            '<stop offset=".5" stop-color="#FFFFFF" stop-opacity=".06"/><stop offset="1" stop-color="#FFFFFF" stop-opacity=".02"/></linearGradient>',
            '<radialGradient id="bgA" cx=".08" cy="0" r=".75"><stop offset="0" stop-color="#7C55E8" stop-opacity=".26"/>'
            '<stop offset="1" stop-color="#7C55E8" stop-opacity="0"/></radialGradient>',
            '<radialGradient id="bgB" cx="1" cy="1" r=".7"><stop offset="0" stop-color="#3FB5D3" stop-opacity=".13"/>'
            '<stop offset="1" stop-color="#3FB5D3" stop-opacity="0"/></radialGradient>',
            '<filter id="glow" x="-40%" y="-50%" width="180%" height="220%"><feGaussianBlur stdDeviation="16"/></filter>',
        ]
        for tone, (a, b) in GRADS.items():
            o.append(f'<linearGradient id="g-{tone}" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="{a}"/>'
                     f'<stop offset="1" stop-color="{b}"/></linearGradient>')
            o.append(f'<linearGradient id="b-{tone}" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="{b}"/>'
                     f'<stop offset=".5" stop-color="{a}"/><stop offset="1" stop-color="{b}" stop-opacity=".55"/></linearGradient>')
            o.append(f'<linearGradient id="t-{tone}" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="{b}" stop-opacity=".30"/>'
                     f'<stop offset=".6" stop-color="{b}" stop-opacity=".07"/><stop offset="1" stop-color="{b}" stop-opacity=".02"/></linearGradient>')
            o.append(f'<linearGradient id="e-{tone}" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="{a}" stop-opacity=".85"/>'
                     f'<stop offset=".55" stop-color="{b}" stop-opacity=".30"/><stop offset="1" stop-color="{b}" stop-opacity=".08"/></linearGradient>')
        for mid, col in sorted(self.markers.items()):
            o.append(f'<marker id="{mid}" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="7" markerHeight="7" '
                     f'orient="auto-start-reverse"><path d="M1.5,1.5 L8.5,5 L1.5,8.5" fill="none" stroke="{col}" '
                     f'stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></marker>')
        o.append("</defs>")
        o.append(f'<rect width="{w}" height="{h}" rx="18" fill="{BG}"/>')
        o.append(f'<rect width="{w}" height="{h}" rx="18" fill="url(#bgA)"/>')
        o.append(f'<rect width="{w}" height="{h}" rx="18" fill="url(#bgB)"/>')
        # header: a gradient pill, a quiet label, the title and one line under it
        o.append(f'<rect x="{m:.1f}" y="34" width="80" height="24" rx="12" fill="url(#g-violet)"/>')
        o.append(f'<text class="s" x="{m + 40:.1f}" y="50.3" font-size="11.5" font-weight="600" fill="{INK}" text-anchor="middle">Figure {fig:02d}</text>')
        o.append(f'<text class="s" x="{m + 94:.1f}" y="50.6" font-size="13" fill="{TEXT3}">{escape(self.eyebrow)}</text>')
        o.append(f'<text class="s" x="{m:.1f}" y="98" font-size="27" font-weight="600" fill="{TEXT}">{escape(self.title)}</text>')
        o.append(f'<text class="s" x="{m:.1f}" y="126" font-size="14" fill="{TEXT2}">{escape(self.subtitle)}</text>')
        o.append(f'<line x1="{m:.1f}" y1="{122 * SY:.1f}" x2="{w - m:.1f}" y2="{122 * SY:.1f}" stroke="#FFFFFF" stroke-opacity=".08" stroke-width="1"/>')
        # mark: a tiny node graph
        mx = w - m - 44
        o.append(f'<path d="M{mx:.1f},68 L{mx + 22:.1f},50 L{mx + 44:.1f},70" stroke="url(#g-teal)" stroke-width="1.8" fill="none" stroke-linejoin="round"/>')
        o.append(f'<circle cx="{mx + 22:.1f}" cy="50" r="8" fill="{BG}" stroke="url(#g-violet)" stroke-width="2.4"/>')
        o.append(f'<circle cx="{mx:.1f}" cy="68" r="5" fill="url(#g-teal)"/><circle cx="{mx + 44:.1f}" cy="70" r="5" fill="url(#g-teal)"/>')
        o.extend(self.el)
        o.append("</svg>")
        return "\n".join(o) + "\n"


def legend(d, y, items):
    """A row of colour keys along the bottom: (tone, text)."""
    x = 40
    for tone, s in items:
        d.dot(x + 4, y - 4, tone, 4.5)
        d.text(x + 15, y, s, 11, TEXT2)
        x += (18 + tw(s, 11) + 30) / SX


def steps(d, y, items, x0=40, x1=W - 40, h=96, gap=22, tone_of=None):
    """A chain of numbered step cards joined by arrows. items: (title, body)."""
    n = len(items)
    w = (x1 - x0 - gap * (n - 1)) / n
    for i, (title, body) in enumerate(items):
        x = x0 + i * (w + gap)
        tone = tone_of(i) if tone_of else "plain"
        t = TONES[tone]
        d._frame(x, y, w, h, tone, title)
        d.badge(x + 22, y + 24, i + 1, tone if tone != "plain" else "teal", 10)
        d.text(x + 41, y + 29, title, 14, TEXT, 700)
        ty = y + 52
        for ln in wrap(body, w * SX - 34, 11):
            d.text(x + 14, ty, ln, 11, "#E6DEF8" if tone == "teal" else TEXT2)
            ty += 14
        if i < n - 1:
            d.arrow([(x + w + 3, y + h / 2), (x + w + gap - 3, y + h / 2)], "grey")


# =============================================================================
# The diagrams
# =============================================================================

def overview():
    d = Doc("overview", "What it does", "One stable path in front of many Quay organisations",
            "The node pulls a virtual path. The proxy resolves it against an ordered list of real organisations.", 470)
    d.node(40, 170, 215, 150, "OpenShift node", ["CRI-O follows the mirror set and", "sends its own pull secret login."],
           kind="Client", mono=["registry.redhat.io/rhel9", "→ …/redhat-operators/rhel9"])
    d.node(395, 150, 260, 190, "quay-virtual-repos", ["Read-only. No image cache or storage.", "Passes the node's login through."],
           tone="teal", kind="Virtual repository proxy")
    d.rect(411, 264, 228, 60, fill="#1B1040", stroke="#B197FC", rx=10, sw=1)
    d.text(424, 283, '"redhat-operators": [', 10.5, "#CDBBFF", mono=True)
    d.text(436, 297, '"pipelines-1-20", "pipelines-1-19"', 9.4, TEXT, 500, mono=True)
    d.text(424, 311, "]", 10.5, "#CDBBFF", mono=True)
    s1 = d.store(790, 140, 210, 110, "pipelines-1-20", ["Quay org, newest version"], "teal")
    s2 = d.store(790, 272, 210, 110, "pipelines-1-19", ["Quay org, previous version"])
    d.arrow([(255, 245), (393, 245)], "teal", label="pull by digest")
    d.arrow([(655, 215), (745, 215), (745, s1[2]), (s1[0], s1[2])], "teal", label="1st", sw=1.7)
    d.arrow([(655, 290), (745, 290), (745, s2[2]), (s2[0], s2[2])], "grey", dash=True, label="2nd")
    d.note(40, 418, "Mirror sets are written once", "They name the virtual path and never a real organisation.", 290)
    d.note(395, 418, "Versions are a list", "Add or retire a version by editing one config file. No restart.", 260)
    d.note(735, 418, "Quay stays in charge", "Every request is authorised by Quay with the client's own login.", 265, "violet")
    return d


def problem():
    d = Doc("problem", "The problem it solves", "A new operator version should not touch the nodes",
            "Without a virtual repository every version changes the mirror list, and changing a mirror list drains nodes.", 520)
    # before
    d.group(40, 150, 465, 318, "Without the proxy", "red")
    d.node(64, 182, 150, 96, "Node", ["IDMS names", "a real org"], kind="Client")
    s1 = d.store(311, 178, 170, 104, "pipelines-1-19", ["org in the IDMS"])
    s2 = d.store(311, 304, 170, 104, "pipelines-1-20", ["new version"], "red")
    d.arrow([(214, s1[2]), (s1[0], s1[2])], "grey", label="pull")
    d.arrow([(139, 278), (139, s2[2]), (s2[0], s2[2])], "red", dash=True, label="IDMS change")
    d.text(64, 434, "Every new version edits the IDMS.", 12, TEXT, 600)
    d.text(64, 450, "Removing or changing a mirror line drains every node.", 11.5, TEXT2)
    # after
    d.group(535, 150, 465, 318, "With the proxy", "green")
    d.node(559, 182, 140, 96, "Node", ["IDMS names", "redhat-operators"], kind="Client")
    d.node(559, 312, 140, 96, "Proxy", ["ordered list", "in config.json"], tone="teal", kind="Virtual repo")
    s3 = d.store(806, 178, 170, 104, "pipelines-1-20", ["tried 1st"], "teal")
    s4 = d.store(806, 304, 170, 104, "pipelines-1-19", ["tried 2nd"])
    d.arrow([(629, 278), (629, 310)], "teal")
    d.arrow([(699, 338), (752, 338), (752, s3[2]), (s3[0], s3[2])], "teal", label="1st")
    d.arrow([(699, 382), (776, 382), (776, s4[2]), (s4[0], s4[2])], "grey", dash=True, label="2nd")
    d.text(559, 434, "A new version edits one config file.", 12, TEXT, 600)
    d.text(559, 450, "The IDMS never changes, so no node is drained.", 11.5, TEXT2)
    legend(d, 498, [("red", "forces a mirror list change"), ("teal", "path a pull takes"), ("grey", "fallback, tried in order")])
    return d


def layout():
    d = Doc("layout", "Where it runs", "On OpenShift, between the nodes and Quay",
            "Nodes pull a version-free path. The proxy answers from the organisations listed in its config.", 590)
    d.group(40, 156, 960, 364, "OpenShift cluster", tab=420)
    d.node(64, 200, 170, 112, "CRI-O on nodes", ["IDMS paths with", "no version in them"], kind="Clients")
    d.node(300, 200, 170, 112, "Route", ["edge TLS"], kind="Ingress", mono=["registry.apps", ".example.com"])
    d.node(536, 190, 200, 132, "quay-virtual-repos", ["Deployment, 3 pods,", "HPA 3 to 6, PDB,", "NetworkPolicy"], tone="teal", kind="Proxy")
    q = d.store(806, 194, 170, 124, "Cluster Quay", ["one org per version"], "teal", "the authority")
    d.node(300, 384, 170, 108, "Config", ["ConfigMap, reloaded", "with no restart"], kind="Versions", mono=["config.json"])
    d.node(806, 384, 170, 108, "Monitoring", ["Prometheus, alerts,", "optional dashboard"], kind="Observability")
    d.arrow([(234, 256), (298, 256)], "teal", sw=1.7)
    d.arrow([(470, 256), (534, 256)], "teal", sw=1.7)
    d.arrow([(736, q[2]), (q[0], q[2])], "teal", sw=1.7)
    d.arrow([(470, 438), (606, 438), (606, 324)], "grey", label="org list")
    d.arrow([(806, 438), (680, 438), (680, 324)], "grey", dash=True, label=":8081")
    legend(d, 556, [("teal", "path a pull takes"), ("grey", "config and monitoring")])
    return d


def pull_sequence():
    d = Doc("pull-sequence", "How a pull is served", "One image pull, request by request",
            "The proxy tries each organisation in order with the node's own login, then streams the layers.", 910)
    cols = [("Node (CRI-O)", 130, "plain"), ("quay-virtual-repos", 390, "teal"), ("Quay", 660, "plain"), ("Object storage", 900, "plain")]
    top, bottom = 150, 866
    for name, x, tone in cols:
        t = TONES[tone]
        d.titled(x - 85, top, 170, 38, name, tone, 14)
        d.add(f'<line x1="{d.X(x):.1f}" y1="{d.Y(top + 38):.1f}" x2="{d.X(x):.1f}" y2="{d.Y(bottom):.1f}" stroke="#FFFFFF" '
              f'stroke-opacity=".14" stroke-width="1.2" stroke-dasharray="2 7" stroke-linecap="round"/>')
    X = {i: c[1] for i, c in enumerate(cols)}
    n = [0]

    def msg(a, b, y, text, mono=None, reply=False, tone=None):
        tone = tone or ("grey" if reply else "teal")
        x1, x2 = X[a], X[b]
        pad = 4 if x2 > x1 else -4
        d.arrow([(x1 + pad, y), (x2 - pad, y)], tone, dash=reply, sw=1.5)
        mx = (x1 + x2) / 2
        if not reply:
            n[0] += 1
            d.badge(min(x1, x2) + 18, y - 13, n[0], tone, 9)
            d.text(min(x1, x2) + 34, y - 9, text, 11.5, TEXT, 500)
        else:
            d.text(mx, y - 8, text, 11.5, TONES[tone]["fg"] if tone != "grey" else TEXT2, 500, "middle")
        if mono:
            d.text(min(x1, x2) + 34, y + 15, mono, 9.5, TEXT3, mono=True)

    def band(y, h, text, tone="teal"):
        t = TONES[tone]
        d.rect(X[1] - 140, y, 280, h, fill=f"url(#t-{tone})", stroke=t["stroke"], rx=15, sw=1)
        d.text(X[1], y + h / 2 + 4, text, 10.5, t["fg"], 500, "middle", mono=True)

    msg(0, 1, 222, "Ping the registry", "GET /v2/")
    msg(1, 0, 266, "401, challenge: Basic", reply=True)
    msg(0, 1, 318, "Manifest by digest, with the pull secret login", "GET /v2/redhat-operators/app/manifests/sha256:abc")
    band(344, 24, "redhat-operators = [org-new, org-old]")
    msg(1, 2, 412, "Token for org-new/app, using the node's login", "GET /v2/auth?scope=…:org-new/app:pull")
    msg(1, 2, 462, "Manifest from org-new", "GET /v2/org-new/app/manifests/sha256:abc")
    msg(2, 1, 506, "404 not found", reply=True, tone="red")
    msg(1, 2, 556, "Token, then manifest from org-old", "GET /v2/org-old/app/manifests/sha256:abc")
    msg(2, 1, 600, "200 manifest", reply=True, tone="green")
    msg(1, 0, 632, "200 manifest, unchanged", reply=True, tone="green")
    band(648, 24, "remembers: sha256:abc lives in org-old", "green")
    msg(0, 1, 716, "Layer", "GET /v2/…/app/blobs/sha256:layer")
    msg(1, 2, 766, "Layer from org-old (known location)")
    msg(2, 1, 798, "302 to storage", reply=True)
    msg(1, 3, 838, "Follow the redirect. The Quay token is not sent", tone="violet")
    ax, bx, sy = d.X(X[0]) + 12, d.X(X[3]) - 6, d.Y(858)
    d.add(f'<path d="M{bx:.1f},{sy:.1f} H{ax:.1f}" fill="none" stroke="{BLUE}" stroke-width="3" stroke-linecap="round" opacity=".85"/>')
    d.add(f'<path d="M{ax + 9:.1f},{sy - 7:.1f} L{ax:.1f},{sy:.1f} L{ax + 9:.1f},{sy + 7:.1f}" fill="none" stroke="{BLUE}" stroke-width="2.6" '
          f'stroke-linecap="round" stroke-linejoin="round" opacity=".9"/>')
    d.text((X[0] + X[1]) / 2, 880, "bytes streamed back to the node", 11, TONES["green"]["fg"], 600, "middle")
    return d


def failover():
    d = Doc("failover", "What happens when something fails", "Every failure answer lets the node move on",
            "A node treats each answer below as: try the next mirror. Nothing in the proxy has to announce a failure.", 500)
    y = 164
    d.node(40, y, 200, 110, "Node pulls", ["an image by digest,", "through the IDMS", "mirror list"], kind="Start")
    d.node(380, y, 240, 110, "quay-virtual-repos", ["in front of Quay"], tone="teal", kind="1st mirror")
    d.node(760, y, 240, 110, "Next mirror", ["another registry or instance,", "if the IDMS lists one"], kind="Optional")
    d.arrow([(240, y + 55), (378, y + 55)], "grey")
    d.arrow([(620, y + 55), (758, y + 55)], "red", dash=True, label="any error")
    for x, w, s in ((380, 240, "Pulled through the proxy"), (760, 240, "Pulled from the next mirror")):
        d.arrow([(x + w / 2, y + 110), (x + w / 2, y + 174)], "green", label="200")
        d.titled(x, y + 176, w, 40, s, "green", 12.5)
    d.caps(40, 416, "The error answers", TEXT3, 9.5)
    rows = [("404", "no organisation has the content", "red"),
            ("502", "registry unreachable, or a tag lookup where an earlier org errored", "red"),
            ("503", "pods not ready, or more than max-in-flight requests at once", "red"),
            ("401", "every token request was refused", "violet")]
    for i, (code, s, tone) in enumerate(rows):
        cx = 40 if i % 2 == 0 else 440
        cy = 430 + (i // 2) * 28
        d.chip(cx, cy, code, tone, text=s)
    return d


def internals():
    d = Doc("internals", "Inside the process", "A small process with no state to lose",
            "Standard library only. Everything it remembers is a short-lived cache it can rebuild.", 560)
    d.node(40, 216, 160, 96, "Client", ["node, skopeo, podman"], kind="Outside")
    d.group(250, 150, 550, 356, "quay-virtual-repos process", "teal")
    d.node(274, 204, 220, 120, "Registry port  :8080", ["lookup order, token exchange,", "redirects, streaming"], tone="teal", kind="internal/oci")
    d.node(274, 376, 220, 106, "Admin port  :8081", ["/metrics  /healthz  /readyz", "never on the Route"], kind="Operations")
    d.node(550, 204, 226, 80, "Config store", ["hot reload every 10 seconds"], kind="internal/config")
    d.node(550, 294, 226, 80, "Token source", ["shared requests, short cache"], kind="Cache")
    d.node(550, 384, 226, 44, "Digest location cache")
    d.node(550, 438, 226, 44, "Metrics exporter")
    d.arrow([(200, 264), (272, 264)], "teal", sw=1.8)
    d.arrow([(494, 244), (548, 244)], "grey")
    d.arrow([(494, 284), (522, 284), (522, 334), (548, 334)], "grey")
    d.arrow([(494, 304), (508, 304), (508, 406), (548, 406)], "grey")
    d.arrow([(494, 460), (548, 460)], "grey")
    up = d.store(850, 204, 150, 124, "Upstream", ["one registry"], mono="per instance")
    d.arrow([(494, 224), (522, 224), (522, 180), (825, 180), (825, up[2]), (up[0], up[2])], "teal", sw=1.8, label="pulls", lpos=(680, 157))
    d.arrow([(384, 482), (384, 530), (925, 530), (925, 334)], "grey", dash=True, label="/readyz asks the registry every time", lpos=(660, 492))
    return d


def lifecycle():
    d = Doc("version-lifecycle", "Operations", "Add a version, then retire the old one",
            "Six steps, none of which touches the IDMS or drains a node.", 336)
    items = [("Mirror", "Create the new org and mirror the version into it."),
             ("Publish", "Add the org to the front of the list in config.json."),
             ("Upgrade", "Point the operator at the new catalog."),
             ("Retire", "Remove the old org from the list."),
             ("Soak", "Watch hits by org for a week."),
             ("Delete", "Delete the old org.")]
    steps(d, 150, items, h=106, gap=18, tone_of=lambda i: "teal" if i in (1, 3) else "plain")
    d.note(40, 288, "Config only", "Steps 2 and 4 are the only changes to the proxy, and both are a one-line edit that is reversible.", 900)
    return d


def install_steps():
    d = Doc("install-openshift", "Install on OpenShift", "Seven steps from images to monitoring",
            "Check the result of each step before the next. Steps 5 and 6 are the only ones that touch the nodes.", 400)
    a = [("Images", "Copy both images to a registry the cluster registry does not back."),
         ("Quay logins", "Orgs, a read team, and a login proven against Quay itself."),
         ("Deploy", "Set your values in an overlay and apply it."),
         ("Verify", "Pods ready, 401 on the Route, a real pull by digest.")]
    b = [("Pull secret", "Add an entry for the proxy's exact host and port."),
         ("Mirror sets", "Version-free paths. Creating an IDMS does not drain nodes. Creating an ITMS does."),
         ("Monitoring", "ServiceMonitor, alerts, optional dashboard.")]
    steps(d, 150, a, h=100)
    y2 = 276
    n = len(b)
    gap = 22
    wa = (W - 80 - gap * (len(a) - 1)) / len(a)
    w = (W - 80 - gap * (n - 1)) / n
    for i, (title, body) in enumerate(b):
        x = 40 + i * (w + gap)
        tone = "violet" if i < 2 else "plain"
        d._frame(x, y2, w, 100, tone, title)
        d.badge(x + 22, y2 + 24, i + 5, tone if tone != "plain" else "teal", 10)
        d.text(x + 41, y2 + 29, title, 14, TEXT, 700)
        ty = y2 + 52
        for ln in wrap(body, w * SX - 34, 11):
            d.text(x + 14, ty, ln, 11, TEXT2)
            ty += 14
        if i < n - 1:
            d.arrow([(x + w + 3, y2 + 50), (x + w + gap - 3, y2 + 50)], "grey")
    d.arrow([(W - 40 - wa / 2, 250), (W - 40 - wa / 2, 263), (40 + w / 2, 263), (40 + w / 2, 274)], "grey")
    return d


def podman_host():
    d = Doc("podman-host", "Install on a podman host", "One systemd service beside Quay on the same host",
            "It serves TLS itself with the host certificate, and reloads config and certificates with no restart.", 480)
    d.node(40, 200, 168, 100, "Clients", ["cluster nodes,", "skopeo, podman"], kind="Pulls")
    d.node(40, 346, 168, 92, "Prometheus", ["optional, and only with", "ADMIN_LISTEN=:8445"], kind="Observability")
    d.group(302, 156, 698, 300, "Registry host: RHEL, podman, systemd", "violet")
    d.node(326, 188, 270, 128, "quay-virtual-repos.service", ["One container, host network, runs as", "user 1001. Restarts on failure."],
           tone="violet", kind="systemd unit", mono=["podman run ... --read-only"])
    mr = d.store(770, 188, 206, 128, "Quay", ["on the same host"], mono=":8443")
    d.node(326, 346, 650, 92, "/etc/quay-virtual-repos/", ["Hot-reloaded: a new config or a renewed certificate is picked up with no restart."],
           kind="Files", mono=["config.json   tls.crt   tls.key   ca-bundle.pem        /etc/sysconfig/quay-virtual-repos"])
    d.arrow([(208, 236), (324, 236)], "violet", label=":8444 TLS", sw=1.7)
    d.arrow([(596, mr[2]), (mr[0], mr[2])], "violet", label="client's login", sw=1.7)
    d.arrow([(208, 392), (256, 392), (256, 284), (324, 284)], "grey", dash=True, label=":8445")
    d.arrow([(461, 346), (461, 318)], "grey")
    return d


def instances():
    d = Doc("instances", "More than one instance", "Two instances, two registries, one mirror list",
            "The node tries the mirrors in order. The instances do not know about each other.", 512)
    d.node(40, 214, 200, 150, "OpenShift node", ["One mirror set lists both", "instances under the same", "virtual path."], kind="Client")
    d.node(380, 150, 250, 120, "quay-virtual-repos", ["--instance-name=main"], tone="teal", kind="Instance")
    d.node(380, 308, 250, 120, "quay-virtual-repos", ["--instance-name=second"], kind="Instance")
    s1 = d.store(790, 150, 210, 120, "Quay", ["first registry"], "teal")
    s2 = d.store(790, 308, 210, 120, "Quay", ["second registry"])
    d.arrow([(240, 264), (310, 264), (310, 210), (378, 210)], "teal", sw=1.7)
    d.arrow([(240, 314), (310, 314), (310, 368), (378, 368)], "grey", dash=True)
    d.badge(310, 210, 1, "teal")
    d.badge(310, 368, 2, "plain")
    d.arrow([(630, s1[2]), (s1[0], s1[2])], "teal", label="client's login", sw=1.7)
    d.arrow([(630, s2[2]), (s2[0], s2[2])], "grey", label="client's login")
    d.note(40, 452, "Same virtual names", "Give both instances the same virtual repository names, so one mirror set line works for either.", 290)
    d.note(380, 452, "The node decides", "It moves to mirror 2 when mirror 1 errors or does not have the image.", 250)
    d.note(735, 452, "Told apart by name", "Each instance carries its own name in its logs and metrics.", 265, "violet")
    return d


def quay_setup():
    d = Doc("quay-setup", "Quay team setup", "One read team in every organisation",
            "The proxy passes the node's login to Quay, so that login must be able to read every organisation behind a virtual name.", 610)
    d.node(40, 196, 190, 116, "Read login", ["the account in the", "nodes' pull secret"], kind="Quay user")
    d.node(40, 366, 190, 116, "Setup script", ["calls the Quay API", "with an OAuth token"], tone="teal", kind="Safe to run again")
    d.group(330, 156, 670, 350, "In each Quay organisation", tab=250)
    cards = [("Team", ["a team named readers,", "with the member role"]),
             ("Member", ["the read login", "joins the team"]),
             ("Default permission", ["repositories created later", "give the team read"]),
             ("Existing repositories", ["every repository already", "there gives the team read"])]
    for i, (title, body) in enumerate(cards):
        x = 354 + (i % 2) * 322
        y = 196 + (i // 2) * 150
        d.node(x, y, 300, 126, title, body, kind=f"Step {i + 1}")
    d.arrow([(230, 254), (328, 254)], "grey", label="joins")
    d.arrow([(230, 424), (328, 424)], "teal", label="sets up", sw=1.7)
    d.note(40, 548, "Why it matters", "Quay answers not found for an organisation a login cannot read, so a missing permission looks exactly like a missing image.", 900)
    return d


ALL = [overview, problem, layout, pull_sequence, failover, internals, lifecycle, install_steps, podman_host, quay_setup, instances]

if __name__ == "__main__":
    here = os.path.dirname(os.path.abspath(__file__))
    bad = 0
    for fn in ALL:
        doc = fn()
        path = os.path.join(here, doc.name + ".svg")
        with open(path, "w", encoding="utf-8") as f:
            f.write(doc.render())
        print("wrote", os.path.relpath(path))
        for w in doc.check():
            bad += 1
            print(f"  layout: {doc.name}: {w}", file=sys.stderr)
    if bad:
        sys.exit(f"{bad} layout problem(s)")
