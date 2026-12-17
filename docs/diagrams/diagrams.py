#!/usr/bin/env python3
"""Draws every diagram in docs/diagrams/ as a standalone SVG.

    python3 docs/diagrams/diagrams.py        (or: make diagrams)

Standard library only. The output is plain SVG with no scripts, no external
fonts and no CSS variables, and it carries its own dark background, so it
renders the same on GitHub in light and dark mode, in a browser and in a PDF.
One visual system for all diagrams: dark rounded cards on a near-black
canvas. Purple (with a soft glow) marks the main path, cyan the backup path,
blue is sync and success, pink is failure. Thin rounded connectors, pill tags.
"""
import os
from xml.sax.saxutils import escape

W = 1040
SANS = "Poppins, 'SF Pro Rounded', 'Nunito Sans', Inter, -apple-system, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, sans-serif"
MONO = "'JetBrains Mono', ui-monospace, SFMono-Regular, Menlo, Consolas, 'DejaVu Sans Mono', monospace"

BG, PANEL, PAPER, CARD = "#0B0B10", "#111116", "#1A1A21", "#14141A"
PURPLE, CYAN, BLUE, PINK, GREY = "#A855F7", "#22B8D6", "#6C8CFF", "#FF5C7A", "#3A3A48"
LINE, LINE2 = "#24242D", "#2E2E3A"
TEXT, TEXT2, TEXT3 = "#F4F4F8", "#A3A3B2", "#6E6E7C"
CODE = "#67D8EE"
INK = "#0B0B10"     # text on a filled accent
# Tone names describe the role; "teal" is the main path and is drawn as the glowing purple card.
TONES = {
    "plain":  dict(fg=TEXT,      stroke=GREY,   fill=PAPER),
    "teal":   dict(fg="#C9A6FF", stroke=PURPLE, fill=PAPER),   # main path
    "violet": dict(fg="#67D8EE", stroke=CYAN,   fill=PAPER),   # backup path
    "green":  dict(fg="#9DB4FF", stroke=BLUE,   fill=PAPER),   # success, sync
    "red":    dict(fg="#FF8FA3", stroke=PINK,   fill=PAPER),   # failure
    "grey":   dict(fg=TEXT2,     stroke="#6E6E7C", fill=PAPER),
}
FIG = {}


def tw(s, size=13, mono=False, bold=False):
    """Estimated text width in px. Errs on the wide side."""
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


def rounded(pts, r=10):
    """An SVG path through pts with rounded corners."""
    d = [f"M{pts[0][0]:g},{pts[0][1]:g}"]
    for i in range(1, len(pts) - 1):
        (x0, y0), (x1, y1), (x2, y2) = pts[i - 1], pts[i], pts[i + 1]
        l1 = ((x1 - x0) ** 2 + (y1 - y0) ** 2) ** .5
        l2 = ((x2 - x1) ** 2 + (y2 - y1) ** 2) ** .5
        rr = min(r, l1 / 2, l2 / 2)
        if rr < 1:
            d.append(f"L{x1:g},{y1:g}")
            continue
        ax, ay = x1 - (x1 - x0) / l1 * rr, y1 - (y1 - y0) / l1 * rr
        bx, by = x1 + (x2 - x1) / l2 * rr, y1 + (y2 - y1) / l2 * rr
        d.append(f"L{ax:g},{ay:g} Q{x1:g},{y1:g} {bx:g},{by:g}")
    d.append(f"L{pts[-1][0]:g},{pts[-1][1]:g}")
    return " ".join(d)


class Doc:
    def __init__(self, name, eyebrow, title, subtitle, h):
        self.name, self.eyebrow, self.title, self.subtitle, self.h = name, eyebrow, title, subtitle, h
        self.el, self.markers = [], {}

    def add(self, s):
        self.el.append(s)

    # --- primitives ---------------------------------------------------------
    def rect(self, x, y, w, h, fill=PAPER, stroke=LINE2, rx=10, sw=1, dash=None):
        d = f' stroke-dasharray="{dash}" stroke-linecap="round"' if dash else ""
        st = f' stroke="{stroke}" stroke-width="{sw:g}"' if stroke else ""
        self.add(f'<rect x="{x:g}" y="{y:g}" width="{w:g}" height="{h:g}" rx="{rx:g}" fill="{fill}"{st}{d}/>')

    def text(self, x, y, s, size=13, fill=TEXT, weight=400, anchor="start", mono=False, spacing=None, cls=None):
        cls = "m" if mono else "s"
        extra = f' text-anchor="{anchor}"' if anchor != "start" else ""
        if weight != 400:
            extra += f' font-weight="{min(weight, 600) if not mono else weight}"'
        if spacing:
            extra += f' letter-spacing="{spacing:g}"'
        self.add(f'<text class="{cls}" x="{x:g}" y="{y:g}" font-size="{size:g}" fill="{fill}"{extra}>{escape(s)}</text>')

    def caps(self, x, y, s, fill=None, size=9, anchor="start"):
        """A tiny spaced capital label above a title."""
        self.text(x, y, s.upper(), size - .5, fill or TEXT3, 500, anchor, spacing=1.1)

    def arrow(self, pts, tone="grey", dash=False, sw=1.6, label=None, lpos=None, lanchor="middle", both=False):
        col = TONES[tone]["stroke"] if tone != "grey" else "#8A8A99"
        mid = f"a-{tone}"
        self.markers[mid] = col
        d = ' stroke-dasharray="3 5"' if dash else ""
        ms = f' marker-start="url(#{mid})"' if both else ""
        self.add(f'<path d="{rounded(pts)}" fill="none" stroke="{col}" stroke-width="{sw:g}" '
                 f'stroke-linejoin="round" stroke-linecap="round"{d} marker-end="url(#{mid})"{ms}/>')
        length = sum(((pts[i + 1][0] - pts[i][0]) ** 2 + (pts[i + 1][1] - pts[i][1]) ** 2) ** .5 for i in range(len(pts) - 1))
        if not both and length >= 30:
            x0, y0 = pts[0]
            self.add(f'<circle cx="{x0:g}" cy="{y0:g}" r="3.4" fill="{BG}" stroke="{col}" stroke-width="1.6"/>')
        if label:
            if lpos is None:
                (x1, y1), (x2, y2) = pts[0], pts[1]
                lpos = ((x1 + x2) / 2, (y1 + y2) / 2 - 7)
            self.label(lpos[0], lpos[1], label, tone, lanchor)

    def label(self, x, y, s, tone="grey", anchor="middle", size=10):
        """A small pill tag."""
        w = tw(s, size, bold=True) + 18
        x0 = x - w / 2 if anchor == "middle" else (x - 9 if anchor == "start" else x - w + 9)
        if tone == "grey":
            fill, ink = "#2A2A36", "#D4D4DE"
        else:
            fill, ink = TONES[tone]["stroke"], INK
        hgt = size + 9
        self.add(f'<rect x="{x0:g}" y="{y - size - 2:g}" width="{w:g}" height="{hgt:g}" rx="{hgt / 2:g}" fill="{fill}"/>')
        self.text(x0 + w / 2, y + 1.5, s, size, ink, 600, "middle")

    def badge(self, cx, cy, n, tone="teal", r=11):
        """A filled circle with a number."""
        if tone == "plain":
            fill, ink = "#2A2A36", TEXT
        else:
            fill, ink = TONES[tone]["stroke"], INK
        self.add(f'<circle cx="{cx:g}" cy="{cy:g}" r="{r:g}" fill="{fill}"/>')
        self.text(cx, cy + r * .36, str(int(n)), r * 1.0, ink, 600, "middle")

    def dot(self, cx, cy, tone="teal", r=3.5):
        self.add(f'<circle cx="{cx:g}" cy="{cy:g}" r="{r:g}" fill="{TONES[tone]["stroke"] if tone != "grey" else "#8A8A99"}"/>')

    def _frame(self, x, y, w, h, tone, bar=True):
        """A dark rounded card. The main path glows purple; other tones carry a coloured bar on top."""
        rx = min(12, h / 3)
        if tone == "teal":
            self.add(f'<rect x="{x + 6:g}" y="{y + 10:g}" width="{w - 12:g}" height="{h - 6:g}" rx="{rx:g}" '
                     f'fill="{PURPLE}" opacity=".38" filter="url(#glow)"/>')
            self.add(f'<rect x="{x:g}" y="{y:g}" width="{w:g}" height="{h:g}" rx="{rx:g}" fill="url(#hero)" '
                     f'stroke="#B77DFF" stroke-opacity=".55" stroke-width="1"/>')
            return
        if tone != "plain" and bar and h >= 44:
            self._barred(x, y, w, h, rx, TONES[tone]["stroke"], 4)
            return
        self.rect(x, y, w, h, fill=PAPER, stroke=LINE2, rx=rx, sw=1)
        if tone != "plain":
            self.rect(x, y, w, h, fill="none", stroke=TONES[tone]["stroke"], rx=rx, sw=1.3)

    def _barred(self, x, y, w, h, rx, col, t):
        """A card whose top edge is a coloured bar that follows the rounded corners."""
        self.add(f'<rect x="{x:g}" y="{y:g}" width="{w:g}" height="{h:g}" rx="{rx:g}" fill="{col}"/>')
        self.add(f'<path d="M{x:g},{y + t:g} H{x + w:g} V{y + h - rx:g} a{rx:g},{rx:g} 0 0 1 {-rx:g},{rx:g} H{x + rx:g} '
                 f'a{rx:g},{rx:g} 0 0 1 {-rx:g},{-rx:g} Z" fill="{PAPER}"/>')

    def _icon(self, cx, cy, tone, kind="grid", hero=False):
        """A round icon: a 2x2 grid for a component, stacked rows for a registry."""
        if hero:
            fill, ink = "#FFFFFF", "#7C3AED"
        elif tone == "plain":
            fill, ink = "#2A2A36", "#B9B9C6"
        else:
            fill, ink = TONES[tone]["stroke"], INK
        self.add(f'<circle cx="{cx:g}" cy="{cy:g}" r="11" fill="{fill}"/>')
        if kind == "grid":
            for dx, dy in ((-4.6, -4.6), (.8, -4.6), (-4.6, .8), (.8, .8)):
                self.add(f'<rect x="{cx + dx:g}" y="{cy + dy:g}" width="3.8" height="3.8" rx="1" fill="{ink}"/>')
        else:
            for dy in (-5, -1.3, 2.4):
                self.add(f'<rect x="{cx - 5:g}" y="{cy + dy:g}" width="10" height="2.6" rx="1.3" fill="{ink}"/>')

    # --- components ---------------------------------------------------------
    def node(self, x, y, w, h, title, lines=(), tone="plain", mono=None, badge=None, kind=None, cube=True):
        """A card: tiny capital label, title, body lines, a mono line and a round icon."""
        t = TONES[tone]
        hero = tone == "teal"
        self._frame(x, y, w, h, tone)
        if h >= 60 and cube and w >= 150:
            self._icon(x + w - 24, y + 25, tone, "grid", hero)
        ty = y + 29
        if kind:
            self.caps(x + 16, y + 23, kind, "#D9C7FF" if hero else (t["fg"] if tone != "plain" else TEXT3))
            ty = y + 43
        self.text(x + 16, ty, title, 14, TEXT, 600)
        ty += 19
        for ln in lines:
            for part in wrap(ln, w - 30, 11.5):
                self.text(x + 16, ty, part, 11.5, "#E1D8F5" if hero else TEXT2)
                ty += 16
        if mono:
            for part in ([mono] if isinstance(mono, str) else mono):
                self.text(x + 16, ty + 2, part, 10.5, "#F1E8FF" if hero else (t["fg"] if tone != "plain" else CODE), 500, mono=True)
                ty += 15
        if badge is not None:
            self.badge(x, y, badge, tone if tone != "plain" else "teal")

    def store(self, x, y, w, h, title, lines=(), tone="plain", mono=None):
        """A registry: a card with a coloured bar, a rows icon, its name and faint content rows.
        Returns (left, right, mid_y, top, bottom) of the card, for arrows."""
        t = TONES[tone]
        col = t["stroke"] if tone != "plain" else "#4A4A5A"
        rx = 12
        self._barred(x, y, w, h, rx, col, 5)
        self.add(f'<circle cx="{x + w / 2:g}" cy="{y + 2.5:g}" r="6.5" fill="{col}" stroke="{BG}" stroke-width="2"/>')
        self._icon(x + 24, y + 32, tone if tone != "plain" else "plain", "rows")
        self.text(x + 43, y + 36.5, title, 13.5, TEXT, 600)
        ty = y + 58
        for ln in lines:
            self.text(x + 16, ty, ln, 11.5, TEXT2)
            ty += 16
        if mono:
            self.text(x + 16, ty + 1, mono, 10.5, t["fg"] if tone != "plain" else CODE, 500, mono=True)
            ty += 16
        # faint rows: the repositories it holds
        widths = (.62, .44, .54, .36)
        i = 0
        ty += 2
        while ty + 6 <= y + h - 10 and i < 4:
            self.add(f'<rect x="{x + 16:g}" y="{ty:g}" width="{(w - 32) * widths[i]:g}" height="5" rx="2.5" fill="#262630"/>')
            self.add(f'<rect x="{x + w - 16 - 22:g}" y="{ty:g}" width="22" height="5" rx="2.5" fill="#20202A"/>')
            ty += 13
            i += 1
        return (x - 4, x + w + 4, y + h / 2, y - 8, y + h)

    def group(self, x, y, w, h, title, tone="grey", tab=18):
        """A zone: a darker rounded panel with a pill label on its top edge."""
        t = TONES[tone]
        self.rect(x, y, w, h, fill=PANEL, stroke=LINE, rx=18, sw=1)
        lw = tw(title, 10.5, bold=True) + 26
        if tone == "grey":
            fill, ink = "#262630", "#D4D4DE"
        else:
            fill, ink = t["stroke"], INK
        self.add(f'<rect x="{x + tab:g}" y="{y - 11:g}" width="{lw:g}" height="22" rx="11" fill="{fill}"/>')
        self.text(x + tab + lw / 2, y + 3.8, title, 10.5, ink, 600, "middle")

    def chip(self, x, y, s, tone="grey", mono=True, size=10.5):
        t = TONES[tone]
        w = tw(s, size, mono) + 20
        self.rect(x, y, w, 21, fill=PAPER, stroke=t["stroke"], rx=10.5, sw=1.2)
        self.text(x + w / 2, y + 14.5, s, size, t["fg"], 600, "middle", mono)
        return w

    def note(self, x, y, head, body, w, tone="teal"):
        """A short header with a coloured dot over a wrapped sentence. Returns the y after it."""
        self.add(f'<line x1="{x:g}" y1="{y - 15:g}" x2="{x + w:g}" y2="{y - 15:g}" stroke="{LINE}" stroke-width="1"/>')
        self.dot(x + 4, y + .5, tone, 4)
        self.text(x + 15, y + 5, head, 12.5, TEXT, 600)
        yy = y + 24
        for ln in wrap(body, w, 11.5):
            self.text(x, yy, ln, 11.5, TEXT2)
            yy += 17
        return yy

    # --- output -------------------------------------------------------------
    def render(self):
        h = self.h
        fig = FIG.setdefault(self.name, len(FIG) + 1)
        o = [
            f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {h}" width="{W}" height="{h}" role="img" '
            f'aria-labelledby="t d">',
            f'<title id="t">{escape(self.title)}</title>',
            f'<desc id="d">{escape(self.subtitle)}</desc>',
            "<defs>",
            f"<style>.s{{font-family:{SANS}}}.m{{font-family:{MONO}}}</style>",
            '<linearGradient id="hero" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#7C3AED"/>'
            '<stop offset=".55" stop-color="#5B2BB5"/><stop offset="1" stop-color="#2E1F5E"/></linearGradient>',
            '<filter id="glow" x="-30%" y="-40%" width="160%" height="190%"><feGaussianBlur stdDeviation="14"/></filter>',
        ]
        for mid, col in sorted(self.markers.items()):
            o.append(f'<marker id="{mid}" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="7" markerHeight="7" '
                     f'orient="auto-start-reverse"><path d="M1.5,1.5 L8.5,5 L1.5,8.5" fill="none" stroke="{col}" '
                     f'stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></marker>')
        o.append("</defs>")
        o.append(f'<rect width="{W}" height="{h}" rx="16" fill="{BG}"/>')
        # header: a cyan pill, a quiet label, the title and one line under it
        o.append(f'<rect x="40" y="28" width="72" height="22" rx="11" fill="{CYAN}"/>')
        o.append(f'<text class="s" x="76" y="43" font-size="10.5" font-weight="600" fill="{INK}" text-anchor="middle">Figure {fig:02d}</text>')
        o.append(f'<text class="s" x="124" y="43.5" font-size="12" fill="{TEXT3}">{escape(self.eyebrow)}</text>')
        o.append(f'<text class="s" x="40" y="83" font-size="23" font-weight="600" fill="{TEXT}">{escape(self.title)}</text>')
        o.append(f'<text class="s" x="40" y="106" font-size="12.5" fill="{TEXT2}">{escape(self.subtitle)}</text>')
        o.append(f'<line x1="40" y1="122" x2="{W - 40}" y2="122" stroke="{LINE}" stroke-width="1"/>')
        # mark: a tiny node graph
        mx = W - 76
        o.append(f'<path d="M{mx},{58} L{mx + 22},{44} M{mx + 22},{44} L{mx + 40},{60}" stroke="{PURPLE}" stroke-width="1.6" fill="none"/>')
        o.append(f'<circle cx="{mx + 22}" cy="44" r="7" fill="{BG}" stroke="{CYAN}" stroke-width="2.2"/>')
        o.append(f'<circle cx="{mx}" cy="58" r="4.5" fill="{PURPLE}"/><circle cx="{mx + 40}" cy="60" r="4.5" fill="{PURPLE}"/>')
        o.extend(self.el)
        o.append("</svg>")
        return "\n".join(o) + "\n"


def legend(d, y, items):
    """A row of colour keys along the bottom: (tone, text)."""
    x = 40
    for tone, s in items:
        d.dot(x + 4, y - 4, tone, 4.5)
        d.text(x + 15, y, s, 11, TEXT2)
        x += 15 + tw(s, 11) + 26


def steps(d, y, items, x0=40, x1=W - 40, h=96, gap=22, tone_of=None):
    """A chain of numbered step cards joined by arrows. items: (title, body)."""
    n = len(items)
    w = (x1 - x0 - gap * (n - 1)) / n
    for i, (title, body) in enumerate(items):
        x = x0 + i * (w + gap)
        tone = tone_of(i) if tone_of else "plain"
        t = TONES[tone]
        d._frame(x, y, w, h, tone)
        d.badge(x + 22, y + 24, i + 1, tone if tone != "plain" else "teal", 10)
        d.text(x + 41, y + 29, title, 14, TEXT, 700)
        ty = y + 52
        for ln in wrap(body, w - 24, 11):
            d.text(x + 14, ty, ln, 11, "#E1D8F5" if tone == "teal" else TEXT2)
            ty += 15
        if i < n - 1:
            d.arrow([(x + w + 3, y + h / 2), (x + w + gap - 3, y + h / 2)], "grey")


# =============================================================================
# The diagrams
# =============================================================================

def overview():
    d = Doc("overview", "What it does", "One stable path in front of many Quay organisations",
            "The node pulls a virtual path. The proxy resolves it against an ordered list of real organisations.", 466)
    d.node(40, 170, 230, 150, "OpenShift node", ["CRI-O follows the IDMS and sends", "its own pull secret login."],
           kind="Client", mono=["registry.redhat.io/rhel9", "→ …/redhat-operators/rhel9"])
    d.node(385, 150, 270, 190, "quay-virtual-repos", ["Read-only. No cache, no storage.", "Passes the node's login through."],
           tone="teal", kind="Virtual repository proxy")
    d.rect(401, 262, 238, 62, fill="#1E1147", stroke="#8F5BE8", rx=8, sw=1)
    d.text(413, 281, '"redhat-operators": [', 10.5, "#C9A6FF", mono=True)
    d.text(425, 296, '"ops-4.21", "ops-4.20"', 10.5, TEXT, 500, mono=True)
    d.text(413, 311, "]", 10.5, "#C9A6FF", mono=True)
    s1 = d.store(790, 136, 210, 122, "Quay org  ops-4.21", ["newest version"], "teal")
    s2 = d.store(790, 268, 210, 122, "Quay org  ops-4.20", ["previous version"])
    d.arrow([(270, 245), (383, 245)], "teal", label="pull by digest", lpos=(327, 237))
    d.arrow([(655, 215), (740, 215), (740, s1[2]), (s1[0], s1[2])], "teal", label="1st", lpos=(698, 207), sw=1.7)
    d.arrow([(655, 290), (740, 290), (740, s2[2]), (s2[0], s2[2])], "grey", dash=True, label="2nd, if not found", lpos=(722, 282))
    d.note(40, 414, "The IDMS is written once", "It names the virtual path and never a real organisation.", 290)
    d.note(385, 414, "Versions are a list", "Add or retire a version by editing one config file. No restart.", 270)
    d.note(735, 414, "Quay stays in charge", "Every request is authorised by Quay with the client's own login.", 265, "violet")
    return d


def problem():
    d = Doc("problem", "The problem it solves", "A new operator version should not touch the nodes",
            "Without a virtual repository every version changes the mirror list, and changing a mirror list drains nodes.", 516)
    # before
    d.group(40, 150, 465, 314, "Without the proxy", "red")
    d.node(64, 180, 150, 92, "Node", ["IDMS names", "a real org"], kind="Client")
    s1 = d.store(330, 174, 150, 112, "pipelines-1-19", ["org in the IDMS"])
    s2 = d.store(330, 290, 150, 112, "pipelines-1-20", ["new version"], "red")
    d.arrow([(214, s1[2]), (s1[0], s1[2])], "grey", label="pull", lpos=(271, s1[2] - 8))
    d.arrow([(139, 272), (139, s2[2]), (s2[0], s2[2])], "red", dash=True, label="needs an IDMS change", lpos=(236, s2[2] - 8))
    d.text(64, 426, "Every new version edits the IDMS.", 12, TEXT, 600)
    d.text(64, 444, "Removing or changing a mirror line drains every node.", 11.5, TEXT2)
    # after
    d.group(535, 150, 465, 314, "With the proxy", "green")
    d.node(559, 180, 130, 92, "Node", ["IDMS names", "redhat-operators"], kind="Client")
    d.node(559, 308, 130, 92, "Proxy", ["ordered list", "in config.json"], tone="teal", kind="Virtual repo")
    s3 = d.store(826, 174, 150, 112, "pipelines-1-20", ["tried 1st"], "teal")
    s4 = d.store(826, 290, 150, 112, "pipelines-1-19", ["tried 2nd"])
    d.arrow([(624, 272), (624, 306)], "teal")
    d.arrow([(689, 330), (750, 330), (750, s3[2]), (s3[0], s3[2])], "teal", label="1st", lpos=(750, 262))
    d.arrow([(689, 372), (760, 372), (760, s4[2]), (s4[0], s4[2])], "grey", dash=True, label="2nd", lpos=(726, 364))
    d.text(559, 426, "A new version edits one config file.", 12, TEXT, 600)
    d.text(559, 444, "The IDMS never changes, so no node is drained.", 11.5, TEXT2)
    legend(d, 494, [("red", "forces a mirror list change"), ("teal", "path a pull takes"), ("grey", "fallback, tried in order")])
    return d


def layout():
    d = Doc("layout", "Production layout", "Two instances, two registries, one mirror list",
            "Nodes try the main instance first and fall back by themselves. The backup does not depend on the cluster.", 666)
    d.group(40, 150, 640, 330, "OpenShift cluster", tab=250)
    d.node(64, 182, 180, 104, "CRI-O on every node", ["Version-free IDMS paths,", "mirrors tried in order."], kind="Clients")
    d.node(300, 182, 160, 104, "Route", ["edge TLS"], kind="Ingress", mono=["registry.apps", ".example.com"])
    d.node(300, 334, 160, 116, "Main instance", ["Deployment, 3 pods,", "HPA 3 to 6, PDB,", "NetworkPolicy"], tone="teal", kind="Proxy")
    cr = d.store(500, 172, 156, 118, "Cluster registry", ["Quay operator"], "teal", "the authority")
    d.node(500, 334, 156, 116, "Registry sync", ["quay-registry-sync,", "a separate project.", "Adds, never replaces."], kind="CronJob")
    d.node(64, 334, 180, 116, "Monitoring", ["Prometheus, alert rules,", "Perses dashboard"], kind="Observability",
           mono=["scrapes :8081 and :8445"])
    d.group(730, 150, 270, 330, "Mirror registry host", "violet", tab=62)
    d.node(754, 182, 222, 116, "Backup instance", ["systemd + podman,", "serves TLS itself"], tone="violet", kind="Proxy",
           mono=["mirror.example.com:8444"])
    mr = d.store(754, 340, 222, 124, "Mirror registry", ["Quay, same host"], "violet", ":8443")
    er = d.store(420, 506, 230, 100, "Existing registry", ["optional third mirror"])
    # arrows
    d.arrow([(244, 222), (298, 222)], "teal", label="1st", lpos=(271, 214), sw=1.7)
    d.arrow([(380, 286), (380, 332)], "teal", sw=1.7)
    d.arrow([(460, 372), (480, 372), (480, cr[2]), (cr[0], cr[2])], "teal", sw=1.7)
    d.arrow([(154, 182), (154, 134), (772, 134), (772, 180)], "violet", label="2nd mirror", lpos=(560, 127), sw=1.7)
    d.arrow([(865, 298), (865, mr[3] - 2)], "violet", sw=1.7)
    d.arrow([(110, 286), (110, 312), (50, 312), (50, er[2]), (er[0], er[2])], "grey", dash=True, label="3rd mirror", lpos=(230, er[2] - 8))
    d.arrow([(578, 334), (578, 296)], "grey", label="reads", lpos=(544, 318))
    d.arrow([(656, mr[2]), (mr[0], mr[2])], "green", label="copies", lpos=(712, mr[2] - 8), sw=1.7)
    d.arrow([(244, 392), (298, 392)], "grey", dash=True)
    legend(d, 642, [("teal", "first mirror: main instance"), ("violet", "second mirror: backup instance"),
                    ("green", "sync, one way"), ("grey", "optional or supporting path")])
    return d


def pull_sequence():
    d = Doc("pull-sequence", "How a pull is served", "One image pull, request by request",
            "The proxy tries each organisation in order with the node's own login, then streams the layers.", 910)
    cols = [("Node (CRI-O)", 130, "plain"), ("quay-virtual-repos", 390, "teal"), ("Quay", 660, "plain"), ("Object storage", 900, "plain")]
    top, bottom = 150, 866
    for name, x, tone in cols:
        t = TONES[tone]
        d._frame(x - 85, top, 170, 38, tone)
        d.text(x, top + 24.5, name, 14, TEXT, 700, "middle")
        d.add(f'<line x1="{x}" y1="{top + 38}" x2="{x}" y2="{bottom}" stroke="{LINE2}" stroke-width="1.2" stroke-dasharray="2 6" stroke-linecap="round"/>')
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
        d.rect(X[1] - 140, y, 280, h, fill=PAPER, stroke=t["stroke"], rx=12, sw=1)
        d.text(X[1], y + h / 2 + 4, text, 10.5, t["fg"], 500, "middle", mono=True)

    msg(0, 1, 222, "Ping the registry", "GET /v2/")
    msg(1, 0, 266, "401, challenge: Basic", reply=True)
    msg(0, 1, 318, "Manifest by digest, with the pull secret login", "GET /v2/redhat-operators/app/manifests/sha256:abc")
    band(344, 24, "redhat-operators = [org-new, org-old]")
    msg(1, 2, 412, "Token for org-new/app, using the node's login", "GET /v2/auth?scope=repository:org-new/app:pull")
    msg(1, 2, 462, "Manifest from org-new", "GET /v2/org-new/app/manifests/sha256:abc")
    msg(2, 1, 506, "404 not found", reply=True, tone="red")
    msg(1, 2, 556, "Token, then manifest from org-old", "GET /v2/org-old/app/manifests/sha256:abc")
    msg(2, 1, 600, "200 manifest", reply=True, tone="green")
    msg(1, 0, 632, "200 manifest, unchanged", reply=True, tone="green")
    band(648, 24, "remembers: sha256:abc lives in org-old", "green")
    msg(0, 1, 716, "Layer", "GET /v2/redhat-operators/app/blobs/sha256:layer")
    msg(1, 2, 766, "Layer from org-old (known location)")
    msg(2, 1, 798, "302 to storage", reply=True)
    msg(1, 3, 838, "Follow the redirect. The Quay token is not sent", tone="violet")
    d.add(f'<path d="M{X[3] - 6},{858} H{X[0] + 12}" fill="none" stroke="{BLUE}" stroke-width="3" stroke-linecap="round" opacity=".8"/>')
    d.add(f'<path d="M{X[0] + 20},{852} L{X[0] + 10},{858} L{X[0] + 20},{864}" fill="none" stroke="{BLUE}" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" opacity=".8"/>')
    d.text((X[0] + X[1]) / 2, 880, "bytes streamed back to the node", 11, TONES["green"]["fg"], 600, "middle")
    return d


def failover():
    d = Doc("failover", "What happens when something fails", "Every failure answer moves the node to its next mirror",
            "The node walks its mirror list by itself. Nothing in the proxy has to detect or announce a failure.", 480)
    y = 160
    d.node(40, y, 186, 100, "Node needs an image", ["by digest, through", "the IDMS mirror list"], kind="Start")
    d.node(290, y, 190, 100, "Main instance", ["on the cluster,", "in front of cluster Quay"], tone="teal", kind="1st mirror")
    d.node(570, y, 190, 100, "Backup instance", ["on the mirror host,", "in front of mirror Quay"], tone="violet", kind="2nd mirror")
    d.node(850, y, 150, 100, "Third mirror", ["optional existing", "registry"], kind="3rd mirror")
    d.arrow([(226, y + 50), (288, y + 50)], "grey")
    d.arrow([(480, y + 50), (568, y + 50)], "red", dash=True, label="any error", lpos=(524, y + 40))
    d.arrow([(760, y + 50), (848, y + 50)], "red", dash=True, label="any error", lpos=(804, y + 40))
    for x, w, s in ((290, 190, "Pulled through main"), (570, 190, "Pulled through backup"), (850, 150, "Pulled from third")):
        d.arrow([(x + w / 2, y + 100), (x + w / 2, y + 148)], "green", label="200", lpos=(x + w / 2 + 26, y + 128))
        d._frame(x, y + 150, w, 38, "green")
        d.text(x + w / 2, y + 174.5, s, 13.5, TEXT, 700, "middle")
    d.caps(40, 388, "The error answers", TEXT3, 9.5)
    rows = [("404", "no organisation has the content", "red"),
            ("502", "registry unreachable, or a tag lookup where an earlier org errored", "red"),
            ("503", "pods not ready, or more than max-in-flight requests at once", "red"),
            ("401", "every token request was refused", "violet")]
    for i, (code, s, tone) in enumerate(rows):
        cx = 40 if i % 2 == 0 else 420
        cy = 402 + (i // 2) * 30
        w = d.chip(cx, cy, code, tone)
        d.text(cx + w + 8, cy + 14.5, s, 11, TEXT2)
    return d


def internals():
    d = Doc("internals", "Inside the process", "A small process with no state to lose",
            "Standard library only. Everything it remembers is a short-lived cache it can rebuild.", 520)
    d.node(40, 196, 160, 96, "Client", ["node, skopeo, podman"], kind="Outside")
    d.group(250, 150, 550, 320, "quay-virtual-repos process", "teal")
    d.node(274, 184, 220, 120, "Registry port  :8080", ["lookup order, token exchange,", "redirects, streaming"], tone="teal", kind="internal/oci")
    d.node(274, 340, 220, 106, "Admin port  :8081", ["/metrics  /healthz  /readyz", "never on the Route"], kind="Operations")
    d.node(550, 176, 226, 74, "Config store", ["hot reload every 10 seconds"], kind="internal/config")
    d.node(550, 262, 226, 74, "Token source", ["shared requests, short cache"], kind="Cache")
    d.node(550, 348, 226, 44, "Digest location cache")
    d.node(550, 402, 226, 44, "Metrics exporter")
    d.arrow([(200, 244), (272, 244)], "teal", sw=1.8)
    d.arrow([(494, 213), (548, 213)], "grey")
    d.arrow([(494, 270), (520, 270), (520, 299), (548, 299)], "grey")
    d.arrow([(494, 290), (510, 290), (510, 370), (548, 370)], "grey")
    d.arrow([(494, 424), (548, 424)], "grey")
    up = d.store(850, 176, 150, 124, "Upstream", ["one registry"], mono="per instance")
    d.arrow([(494, 196), (534, 196), (534, 164), (818, 164), (818, up[2]), (up[0], up[2])], "teal", sw=1.8, label="pulls", lpos=(680, 157))
    d.arrow([(384, 446), (384, 492), (925, 492), (925, 306)], "grey", dash=True, label="/readyz asks the registry every time", lpos=(660, 492))
    return d


def lifecycle():
    d = Doc("version-lifecycle", "Operations", "Add a version, then retire the old one",
            "Seven steps, none of which touches the IDMS or drains a node.", 348)
    items = [("Mirror", "New org on both registries, then mirror into the main one."),
             ("Publish", "Add the org to the front of both config files."),
             ("Sync", "Copy the new org to the backup registry."),
             ("Upgrade", "Point the operator at the new catalog."),
             ("Retire", "Remove the old org from both config files."),
             ("Soak", "Watch hits by org for a week."),
             ("Delete", "Delete the old org on both registries.")]
    steps(d, 150, items, h=118, gap=16, tone_of=lambda i: "teal" if i in (1, 4) else "plain")
    d.note(40, 300, "Config only", "Steps 2 and 5 are the only changes to the proxy, and both are a one-line edit that is reversible.", 900)
    return d


def install_steps():
    d = Doc("install-openshift", "Install on OpenShift", "Eight steps from images to monitoring",
            "Check the result of each step before the next. Steps 5 and 6 are the only ones that touch the nodes.", 400)
    a = [("Images", "Copy both images to a registry the cluster registry does not back."),
         ("Quay logins", "Orgs, a read team, and a login proven against Quay itself."),
         ("Deploy", "Set your values in an overlay and apply it."),
         ("Verify", "Pods ready, 401 on the Route, a real pull by digest.")]
    b = [("Pull secret", "Add an entry for the proxy's exact host and port."),
         ("IDMS", "Version-free paths. Adding mirrors does not drain."),
         ("Backup registry", "Copy the same images to it with quay-registry-sync."),
         ("Monitoring", "ServiceMonitor, alerts, optional dashboard.")]
    steps(d, 150, a, h=100)
    y2 = 276
    n = len(b)
    gap = 22
    w = (W - 80 - gap * (n - 1)) / n
    for i, (title, body) in enumerate(b):
        x = 40 + i * (w + gap)
        tone = "violet" if i < 2 else "plain"
        t = TONES[tone]
        d._frame(x, y2, w, 100, tone)
        d.badge(x + 22, y2 + 24, i + 5, tone if tone != "plain" else "teal", 10)
        d.text(x + 41, y2 + 29, title, 14, TEXT, 700)
        ty = y2 + 52
        for ln in wrap(body, w - 24, 11):
            d.text(x + 14, ty, ln, 11, "#E1D8F5" if tone == "teal" else TEXT2)
            ty += 15
        if i < n - 1:
            d.arrow([(x + w + 3, y2 + 50), (x + w + gap - 3, y2 + 50)], "grey")
    d.arrow([(W - 40 - w / 2, 250), (W - 40 - w / 2, 263), (40 + w / 2, 263), (40 + w / 2, 274)], "grey")
    return d


def podman_host():
    d = Doc("podman-host", "Backup instance", "One systemd service beside the mirror registry",
            "It serves TLS itself with the host certificate and needs nothing from the cluster to start.", 470)
    d.node(40, 200, 170, 96, "Cluster nodes", ["second mirror in the IDMS"], kind="Clients")
    d.node(40, 340, 170, 86, "Cluster monitoring", ["optional scrape"], kind="Observability")
    d.group(290, 150, 710, 290, "Mirror registry host: RHEL, podman, systemd", "violet")
    d.node(314, 184, 280, 128, "quay-virtual-repos.service", ["One container, host network,", "runs as user 1001. Restarts on failure."],
           tone="violet", kind="systemd unit", mono=["--instance-name=backup"])
    mr = d.store(770, 180, 206, 130, "Mirror registry", ["Quay on the same host"], mono=":8443")
    d.node(314, 340, 662, 88, "/etc/quay-virtual-repos/", ["Hot-reloaded: a new config or a renewed certificate is picked up with no restart."],
           kind="Files", mono=["config.json   tls.crt   tls.key   ca-bundle.pem        /etc/sysconfig/quay-virtual-repos"])
    d.arrow([(210, 248), (312, 248)], "violet", label=":8444 TLS", lpos=(260, 240), sw=1.7)
    d.arrow([(594, mr[2]), (mr[0], mr[2])], "violet", label="pulls, with the node's login", lpos=(680, mr[2] - 12), sw=1.7)
    d.arrow([(210, 383), (262, 383), (262, 290), (312, 290)], "grey", dash=True, label=":8445 metrics", lpos=(262, 336))
    d.arrow([(454, 340), (454, 314)], "grey")
    return d


ALL = [overview, problem, layout, pull_sequence, failover, internals, lifecycle, install_steps, podman_host]

if __name__ == "__main__":
    here = os.path.dirname(os.path.abspath(__file__))
    for fn in ALL:
        doc = fn()
        path = os.path.join(here, doc.name + ".svg")
        with open(path, "w", encoding="utf-8") as f:
            f.write(doc.render())
        print("wrote", os.path.relpath(path))
