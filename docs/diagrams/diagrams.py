#!/usr/bin/env python3
"""Draws every diagram in docs/diagrams/ as a standalone SVG.

    python3 docs/diagrams/diagrams.py        (or: make diagrams)

Standard library only. The output is plain SVG with no scripts, no external
fonts and no CSS variables, so it renders the same on GitHub in light and dark
mode, in a browser and in a PDF. One visual system for all diagrams: warm
paper, white cards with a coloured spine, serif titles, teal for the main
path, violet for the backup path, green for success and red for failure.
"""
import os
from xml.sax.saxutils import escape

W = 1040
SANS = "Inter, -apple-system, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, sans-serif"
SERIF = "'Source Serif 4', 'Iowan Old Style', 'Palatino Linotype', Palatino, Georgia, 'Times New Roman', serif"
MONO = "'JetBrains Mono', ui-monospace, SFMono-Regular, Menlo, Consolas, 'DejaVu Sans Mono', monospace"

PAPER, CARD, BAND = "#FAF8F4", "#FFFFFF", "#F1EEE6"
LINE, LINE2 = "#E2DDD2", "#CFC8BA"
TEXT, TEXT2, TEXT3 = "#1C2230", "#566072", "#8A93A3"
CODE = "#3D5A80"
TONES = {
    "plain":  dict(fg=TEXT,      stroke=LINE2,     fill=CARD,      spine="#AEB5C0"),
    "teal":   dict(fg="#0B6E6D", stroke="#0E7C7B", fill="#E6F3F1", spine="#0E7C7B"),
    "violet": dict(fg="#5B3FA8", stroke="#6B4FBB", fill="#EFEBFA", spine="#6B4FBB"),
    "green":  dict(fg="#22703F", stroke="#2E8B57", fill="#E7F4EA", spine="#2E8B57"),
    "red":    dict(fg="#B03A34", stroke="#C2413B", fill="#FBEBE9", spine="#C2413B"),
    "grey":   dict(fg=TEXT2,     stroke="#8A93A3", fill=CARD,      spine="#AEB5C0"),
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


class Doc:
    def __init__(self, name, eyebrow, title, subtitle, h):
        self.name, self.eyebrow, self.title, self.subtitle, self.h = name, eyebrow, title, subtitle, h
        self.el, self.markers = [], {}

    def add(self, s):
        self.el.append(s)

    # --- primitives ---------------------------------------------------------
    def rect(self, x, y, w, h, fill=CARD, stroke=LINE2, rx=8, sw=1.1, dash=None):
        d = f' stroke-dasharray="{dash}"' if dash else ""
        st = f' stroke="{stroke}" stroke-width="{sw:g}"' if stroke else ""
        self.add(f'<rect x="{x:g}" y="{y:g}" width="{w:g}" height="{h:g}" rx="{rx:g}" fill="{fill}"{st}{d}/>')

    def text(self, x, y, s, size=13, fill=TEXT, weight=400, anchor="start", mono=False, spacing=None):
        cls = "m" if mono else "s"
        extra = f' text-anchor="{anchor}"' if anchor != "start" else ""
        if weight != 400:
            extra += f' font-weight="{weight}"'
        if spacing:
            extra += f' letter-spacing="{spacing:g}"'
        self.add(f'<text class="{cls}" x="{x:g}" y="{y:g}" font-size="{size:g}" fill="{fill}"{extra}>{escape(s)}</text>')

    def caps(self, x, y, s, fill=None, size=10, anchor="start"):
        self.text(x, y, s.upper(), size, fill or TONES["teal"]["fg"], 700, anchor, spacing=1.6)

    def arrow(self, pts, tone="grey", dash=False, sw=1.6, label=None, lpos=None, lanchor="middle", both=False):
        col = TONES[tone]["stroke"]
        mid = f"a-{tone}"
        self.markers[mid] = col
        d = ' stroke-dasharray="2 5"' if dash else ""
        # rounded corners on every bend
        path = f"M{pts[0][0]:g},{pts[0][1]:g}"
        r = 9
        for i in range(1, len(pts)):
            x, y = pts[i]
            if i < len(pts) - 1:
                px, py = pts[i - 1]
                nx, ny = pts[i + 1]
                d1 = max(abs(x - px) + abs(y - py), 1)
                d2 = max(abs(nx - x) + abs(ny - y), 1)
                rr = min(r, d1 / 2, d2 / 2)
                ax, ay = x - (x - px) / d1 * rr, y - (y - py) / d1 * rr
                bx, by = x + (nx - x) / d2 * rr, y + (ny - y) / d2 * rr
                path += f" L{ax:g},{ay:g} Q{x:g},{y:g} {bx:g},{by:g}"
            else:
                path += f" L{x:g},{y:g}"
        ms = f' marker-start="url(#{mid})"' if both else ""
        self.add(f'<path d="{path}" fill="none" stroke="{col}" stroke-width="{sw:g}" stroke-linejoin="round" '
                 f'stroke-linecap="round"{d} marker-end="url(#{mid})"{ms}/>')
        if label:
            if lpos is None:
                (x1, y1), (x2, y2) = pts[0], pts[1]
                lpos = ((x1 + x2) / 2, (y1 + y2) / 2 - 7)
            self.label(lpos[0], lpos[1], label, tone, lanchor)

    def label(self, x, y, s, tone="grey", anchor="middle", size=11):
        """Small text in a pill so it stays readable over lines."""
        w = tw(s, size) + 14
        x0 = x - w / 2 if anchor == "middle" else (x - 7 if anchor == "start" else x - w + 7)
        t = TONES[tone]
        self.rect(x0, y - size - 1, w, size + 8, fill=PAPER, stroke=t["stroke"] if tone != "grey" else LINE2, rx=(size + 8) / 2, sw=.9)
        self.text(x, y + 1, s, size, t["fg"], 600, anchor)

    def badge(self, cx, cy, n, tone="teal", r=11):
        t = TONES[tone]
        self.add(f'<circle cx="{cx:g}" cy="{cy:g}" r="{r:g}" fill="{t["stroke"] if tone != "plain" else TEXT}"/>')
        self.text(cx, cy + 4.2, str(n), 12 if r > 9.5 else 10.5, "#FFFFFF", 700, "middle")

    def dot(self, cx, cy, tone="teal", r=3.5):
        self.add(f'<circle cx="{cx:g}" cy="{cy:g}" r="{r:g}" fill="{TONES[tone]["stroke"]}"/>')

    def _card(self, x, y, w, h, tone, rx=8):
        """A card with a soft drop edge and a coloured spine down its left side."""
        t = TONES[tone]
        self.add(f'<rect x="{x + 1.5:g}" y="{y + 2.5:g}" width="{w:g}" height="{h:g}" rx="{rx:g}" fill="#1C2230" opacity=".06"/>')
        self.rect(x, y, w, h, fill=t["fill"], stroke=t["stroke"] if tone != "plain" else LINE2, rx=rx, sw=1.1)
        self.add(f'<path d="M{x + 5:g},{y + .5:g} H{x + rx:g} Q{x + .5:g},{y + .5:g} {x + .5:g},{y + rx:g} V{y + h - rx:g} '
                 f'Q{x + .5:g},{y + h - .5:g} {x + rx:g},{y + h - .5:g} H{x + 5:g} Z" fill="{t["spine"]}"/>')

    # --- components ---------------------------------------------------------
    def node(self, x, y, w, h, title, lines=(), tone="plain", mono=None, badge=None, kind=None):
        """A card with a small caps kind, a title, body lines and a mono line."""
        t = TONES[tone]
        self._card(x, y, w, h, tone)
        ty = y + 27
        if kind:
            self.caps(x + 18, y + 21, kind, t["fg"] if tone != "plain" else TEXT3, 8.5)
            ty = y + 41
        self.text(x + 18, ty, title, 14, TEXT, 700)
        ty += 19
        for ln in lines:
            for part in wrap(ln, w - 32, 11.5):
                self.text(x + 18, ty, part, 11.5, TEXT2)
                ty += 16
        if mono:
            for part in ([mono] if isinstance(mono, str) else mono):
                self.text(x + 18, ty + 2, part, 10.5, t["fg"] if tone != "plain" else CODE, 500, mono=True)
                ty += 15
        if badge is not None:
            self.badge(x, y, badge, tone if tone != "plain" else "teal")

    def store(self, x, y, w, h, title, lines=(), tone="plain", mono=None):
        """A registry or storage, drawn as a cylinder."""
        t = TONES[tone]
        st = t["stroke"] if tone != "plain" else "#AEB5C0"
        ry = 11
        self.add(f'<path d="M{x:g},{y + ry:g} V{y + h - ry:g} A{w / 2:g},{ry} 0 0 0 {x + w:g},{y + h - ry:g} V{y + ry:g}" '
                 f'fill="{t["fill"]}" stroke="{st}" stroke-width="1.2"/>')
        self.add(f'<ellipse cx="{x + w / 2:g}" cy="{y + ry:g}" rx="{w / 2:g}" ry="{ry}" fill="{CARD if tone == "plain" else t["fill"]}" '
                 f'stroke="{st}" stroke-width="1.2"/>')
        self.add(f'<ellipse cx="{x + w / 2:g}" cy="{y + ry:g}" rx="{w / 2 - 7:g}" ry="{ry - 4.5}" fill="{st}" opacity=".16"/>')
        ty = y + 2 * ry + 24
        self.text(x + w / 2, ty, title, 13.5, TEXT, 700, "middle")
        ty += 17
        for ln in lines:
            self.text(x + w / 2, ty, ln, 11.5, TEXT2, anchor="middle")
            ty += 16
        if mono:
            self.text(x + w / 2, ty + 1, mono, 10.5, t["fg"] if tone != "plain" else CODE, 500, "middle", mono=True)

    def group(self, x, y, w, h, title, tone="grey"):
        """A tinted zone around related nodes with a label tab on its top edge."""
        t = TONES[tone]
        fill = BAND if tone == "grey" else t["fill"]
        self.rect(x, y, w, h, fill=fill, stroke=LINE2 if tone == "grey" else t["stroke"], rx=14, sw=1)
        if tone != "grey":
            self.add(f'<rect x="{x + 1:g}" y="{y + 1:g}" width="{w - 2:g}" height="{h - 2:g}" rx="13" fill="{PAPER}" opacity=".55"/>')
        lw = tw(title.upper(), 9.5, bold=True) + len(title) * 1.6 + 24
        self.rect(x + 20, y - 11, lw, 22, fill=TEXT if tone == "grey" else t["stroke"], stroke=None, rx=11)
        self.text(x + 32, y + 3.5, title.upper(), 9.5, "#FFFFFF", 700, spacing=1.6)

    def chip(self, x, y, s, tone="grey", mono=True, size=10.5):
        t = TONES[tone]
        w = tw(s, size, mono) + 18
        self.rect(x, y, w, 21, fill=t["fill"] if tone != "grey" else CARD, stroke=t["stroke"] if tone != "grey" else LINE2, rx=10.5, sw=1)
        self.text(x + w / 2, y + 14.5, s, size, t["fg"], 600, "middle", mono)
        return w

    def note(self, x, y, head, body, w, tone="teal"):
        """A caps heading over a wrapped sentence, with a rule above. Returns the y after it."""
        col = TONES[tone]["fg"]
        self.add(f'<rect x="{x:g}" y="{y - 16:g}" width="{w:g}" height="1" fill="{LINE2}"/>')
        self.add(f'<rect x="{x:g}" y="{y - 17:g}" width="28" height="3" fill="{TONES[tone]["stroke"]}"/>')
        self.caps(x, y + 4, head, col, 9.5)
        yy = y + 23
        for ln in wrap(body, w, 12):
            self.text(x, yy, ln, 12, TEXT2)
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
            f"<style>.s{{font-family:{SANS}}}.m{{font-family:{MONO}}}.h{{font-family:{SERIF}}}</style>",
            f'<clipPath id="frame"><rect width="{W}" height="{h}" rx="14"/></clipPath>',
        ]
        for mid, col in sorted(self.markers.items()):
            o.append(f'<marker id="{mid}" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="7" markerHeight="7" '
                     f'orient="auto-start-reverse"><path d="M1.5,1.5 L8.5,5 L1.5,8.5" fill="none" stroke="{col}" '
                     f'stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></marker>')
        o.append("</defs>")
        o.append(f'<rect width="{W}" height="{h}" rx="14" fill="{PAPER}"/>')
        # a three-colour band along the top: the project's own signature
        o.append(f'<g clip-path="url(#frame)"><rect width="{W * .62:g}" height="6" fill="#0E7C7B"/>'
                 f'<rect x="{W * .62:g}" width="{W * .26:g}" height="6" fill="#6B4FBB"/>'
                 f'<rect x="{W * .88:g}" width="{W * .12:g}" height="6" fill="#1C2230"/></g>')
        o.append(f'<rect x=".5" y=".5" width="{W - 1}" height="{h - 1}" rx="14" fill="none" stroke="{LINE2}"/>')
        # header
        o.append(f'<rect x="40" y="29" width="54" height="20" rx="4" fill="{TEXT}"/>')
        o.append(f'<text class="m" x="67" y="43" font-size="10" font-weight="600" fill="#FFFFFF" text-anchor="middle">FIG {fig:02d}</text>')
        o.append(f'<text class="s" x="104" y="43" font-size="10" font-weight="700" letter-spacing="1.8" fill="{TONES["teal"]["fg"]}">'
                 f'{escape(self.eyebrow.upper())}</text>')
        o.append(f'<text class="h" x="40" y="80" font-size="25" font-weight="700" fill="{TEXT}">{escape(self.title)}</text>')
        o.append(f'<text class="s" x="40" y="103" font-size="13" fill="{TEXT2}">{escape(self.subtitle)}</text>')
        # mark: several layers resolving to one
        mx, my = W - 40, 30
        for i, (wd, col) in enumerate(((26, "#0E7C7B"), (20, "#6B4FBB"), (14, "#AEB5C0"))):
            o.append(f'<rect x="{mx - wd:g}" y="{my + i * 7:g}" width="{wd}" height="4" rx="2" fill="{col}"/>')
        o.append(f'<text class="m" x="{mx - 36}" y="{my + 13}" font-size="9.5" fill="{TEXT3}" text-anchor="end">quay-virtual-repos</text>')
        o.extend(self.el)
        o.append("</svg>")
        return "\n".join(o) + "\n"


def legend(d, y, items):
    """A row of colour keys along the bottom: (tone, text)."""
    x = 40
    for tone, s in items:
        d.dot(x + 4, y - 4, tone, 4)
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
        d.rect(x, y, w, h, fill=t["fill"], stroke=t["stroke"], sw=1.6 if tone != "plain" else 1.2)
        d.badge(x + 20, y + 22, i + 1, tone if tone != "plain" else "teal", 10)
        d.text(x + 37, y + 26.5, title, 13, TEXT, 600)
        ty = y + 48
        for ln in wrap(body, w - 24, 11):
            d.text(x + 14, ty, ln, 11, TEXT2)
            ty += 15
        if i < n - 1:
            d.arrow([(x + w + 3, y + h / 2), (x + w + gap - 3, y + h / 2)], "grey")


# =============================================================================
# The diagrams
# =============================================================================

def overview():
    d = Doc("overview", "What it does", "One stable path in front of many Quay organisations",
            "The node pulls a virtual path. The proxy resolves it against an ordered list of real organisations.", 430)
    d.node(40, 170, 230, 150, "OpenShift node", ["CRI-O follows the IDMS and sends", "its own pull secret login."],
           kind="Client", mono=["registry.redhat.io/rhel9", "→ …/redhat-operators/rhel9"])
    d.node(385, 150, 270, 190, "quay-virtual-repos", ["Read-only. No cache, no storage.", "Passes the node's login through."],
           tone="teal", kind="Virtual repository proxy")
    d.rect(401, 262, 238, 62, fill=CARD, stroke=LINE2, rx=5, sw=1)
    d.text(413, 281, '"redhat-operators": [', 10.5, CODE, mono=True)
    d.text(425, 296, '"ops-4.21", "ops-4.20"', 10.5, TEXT, 500, mono=True)
    d.text(413, 311, "]", 10.5, CODE, mono=True)
    d.store(790, 138, 210, 100, "Quay org  ops-4.21", ["newest version"], "teal")
    d.store(790, 262, 210, 100, "Quay org  ops-4.20", ["previous version"])
    d.arrow([(270, 245), (383, 245)], "teal", label="pull by digest", lpos=(327, 237))
    d.arrow([(655, 215), (720, 215), (720, 188), (788, 188)], "teal", label="1st", lpos=(722, 178), sw=1.7)
    d.arrow([(655, 275), (720, 275), (720, 312), (788, 312)], "grey", dash=True, label="2nd, if not found", lpos=(722, 334))
    d.note(40, 378, "The IDMS is written once", "It names the virtual path and never a real organisation.", 290)
    d.note(385, 378, "Versions are a list", "Add or retire a version by editing one config file. No restart.", 270)
    d.note(735, 378, "Quay stays in charge", "Every request is authorised by Quay with the client's own login.", 265, "violet")
    return d


def problem():
    d = Doc("problem", "The problem it solves", "A new operator version should not touch the nodes",
            "Without a virtual repository every version changes the mirror list, and changing a mirror list drains nodes.", 500)
    # before
    d.group(40, 150, 465, 300, "Without the proxy", "red")
    d.node(64, 180, 150, 78, "Node", ["IDMS names a real org"], kind="Client")
    d.store(330, 172, 150, 96, "pipelines-1-19", ["org in the IDMS"])
    d.store(330, 296, 150, 96, "pipelines-1-20", ["new version"], "red")
    d.arrow([(214, 219), (328, 219)], "grey", label="pull", lpos=(271, 211))
    d.arrow([(139, 258), (139, 344), (328, 344)], "red", dash=True, label="needs an IDMS change", lpos=(234, 336))
    d.text(64, 414, "Every new version edits the IDMS.", 12, TEXT, 600)
    d.text(64, 432, "Removing or changing a mirror line drains every node.", 11.5, TEXT2)
    # after
    d.group(535, 150, 465, 300, "With the proxy", "green")
    d.node(559, 180, 120, 78, "Node", ["IDMS names", "redhat-operators"], kind="Client")
    d.node(559, 300, 120, 92, "Proxy", ["ordered list", "in config.json"], tone="teal", kind="Virtual repo")
    d.store(826, 172, 150, 96, "pipelines-1-20", ["tried 1st"], "teal")
    d.store(826, 296, 150, 96, "pipelines-1-19", ["tried 2nd"])
    d.arrow([(619, 258), (619, 298)], "teal")
    d.arrow([(679, 330), (750, 330), (750, 220), (824, 220)], "teal", label="1st", lpos=(752, 268))
    d.arrow([(679, 360), (824, 360)], "grey", dash=True, label="2nd", lpos=(752, 352))
    d.text(559, 414, "A new version edits one config file.", 12, TEXT, 600)
    d.text(559, 432, "The IDMS never changes, so no node is drained.", 11.5, TEXT2)
    legend(d, 478, [("red", "forces a mirror list change"), ("teal", "path a pull takes"), ("grey", "fallback, tried in order")])
    return d


def layout():
    d = Doc("layout", "Production layout", "Two instances, two registries, one mirror list",
            "Nodes try the main instance first and fall back by themselves. The backup does not depend on the cluster.", 640)
    d.group(40, 150, 640, 330, "OpenShift cluster")
    d.node(64, 182, 180, 104, "CRI-O on every node", ["Version-free IDMS paths,", "mirrors tried in order."], kind="Clients")
    d.node(300, 182, 160, 104, "Route", ["edge TLS"], kind="Ingress", mono=["registry.apps", ".example.com"])
    d.node(300, 334, 160, 116, "Main instance", ["Deployment, 3 pods,", "HPA 3 to 6, PDB,", "NetworkPolicy"], tone="teal", kind="Proxy")
    d.store(500, 172, 156, 114, "Cluster registry", ["Quay operator"], "teal", "the authority")
    d.node(500, 334, 156, 116, "Sync job", ["CronJob, weekly", "and by hand.", "Adds, never replaces."], kind="CronJob")
    d.node(64, 334, 180, 116, "Monitoring", ["Prometheus, alert rules,", "Perses dashboard"], kind="Observability",
           mono=["scrapes :8081 and :8445"])
    d.group(730, 150, 270, 330, "Mirror registry host", "violet")
    d.node(754, 182, 222, 116, "Backup instance", ["systemd + podman,", "serves TLS itself"], tone="violet", kind="Proxy",
           mono=["mirror.example.com:8444"])
    d.store(754, 344, 222, 106, "Mirror registry", ["Quay, same host"], "violet", ":8443")
    d.store(420, 520, 230, 88, "Existing registry", ["optional third mirror"])
    # arrows
    d.arrow([(244, 222), (298, 222)], "teal", label="1st", lpos=(271, 214), sw=1.7)
    d.arrow([(380, 286), (380, 332)], "teal", sw=1.7)
    d.arrow([(460, 372), (480, 372), (480, 262), (498, 262)], "teal", sw=1.7)
    d.arrow([(154, 182), (154, 132), (865, 132), (865, 180)], "violet", label="2nd mirror", lpos=(700, 126), sw=1.7)
    d.arrow([(865, 298), (865, 342)], "violet", sw=1.7)
    d.arrow([(110, 286), (110, 312), (50, 312), (50, 564), (418, 564)], "grey", dash=True, label="3rd mirror", lpos=(230, 556))
    d.arrow([(578, 334), (578, 288)], "grey", label="reads", lpos=(606, 316))
    d.arrow([(656, 400), (752, 400)], "green", label="copies", lpos=(704, 392), sw=1.7)
    d.arrow([(244, 392), (298, 392)], "grey", dash=True)
    legend(d, 616, [("teal", "first mirror: main instance"), ("violet", "second mirror: backup instance"),
                    ("green", "sync, one way"), ("grey", "optional or supporting path")])
    return d


def pull_sequence():
    d = Doc("pull-sequence", "How a pull is served", "One image pull, request by request",
            "The proxy tries each organisation in order with the node's own login, then streams the layers.", 910)
    cols = [("Node (CRI-O)", 130, "plain"), ("quay-virtual-repos", 390, "teal"), ("Quay", 660, "plain"), ("Object storage", 900, "plain")]
    top, bottom = 150, 866
    for name, x, tone in cols:
        t = TONES[tone]
        d.rect(x - 85, top, 170, 38, fill=t["fill"], stroke=t["stroke"], sw=1.6 if tone != "plain" else 1.2)
        d.text(x, top + 24, name, 13, TEXT, 600, "middle")
        d.add(f'<line x1="{x}" y1="{top + 38}" x2="{x}" y2="{bottom}" stroke="{LINE2}" stroke-width="1" stroke-dasharray="3 5"/>')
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
        d.rect(X[1] - 118, y, 236, h, fill=PAPER, stroke=t["stroke"], rx=4, sw=1, dash="2 4")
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
    d.add(f'<path d="M{X[3] - 6},{858} H{X[0] + 12}" fill="none" stroke="#2E8B57" stroke-width="3" stroke-linecap="round" opacity=".6"/>')
    d.add(f'<path d="M{X[0] + 20},{852} L{X[0] + 10},{858} L{X[0] + 20},{864}" fill="none" stroke="#2E8B57" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" opacity=".8"/>')
    d.text((X[0] + X[1]) / 2, 880, "bytes streamed back to the node", 11, TONES["green"]["fg"], 600, "middle")
    return d


def failover():
    d = Doc("failover", "What happens when something fails", "Every failure answer moves the node to its next mirror",
            "The node walks its mirror list by itself. Nothing in the proxy has to detect or announce a failure.", 480)
    y = 160
    d.node(40, y, 170, 100, "Node needs an image", ["by digest, through", "the IDMS mirror list"], kind="Start")
    d.node(290, y, 190, 100, "Main instance", ["on the cluster,", "in front of cluster Quay"], tone="teal", kind="1st mirror")
    d.node(570, y, 190, 100, "Backup instance", ["on the mirror host,", "in front of mirror Quay"], tone="violet", kind="2nd mirror")
    d.node(850, y, 150, 100, "Third mirror", ["optional existing", "registry"], kind="3rd mirror")
    d.arrow([(210, y + 50), (288, y + 50)], "grey")
    d.arrow([(480, y + 50), (568, y + 50)], "red", dash=True, label="any error", lpos=(524, y + 40))
    d.arrow([(760, y + 50), (848, y + 50)], "red", dash=True, label="any error", lpos=(804, y + 40))
    for x, w, s in ((290, 190, "Pulled through main"), (570, 190, "Pulled through backup"), (850, 150, "Pulled from third")):
        d.arrow([(x + w / 2, y + 100), (x + w / 2, y + 148)], "green", label="200", lpos=(x + w / 2 + 26, y + 128))
        d.rect(x, y + 150, w, 36, fill=TONES["green"]["fill"], stroke=TONES["green"]["stroke"], sw=1.2)
        d.text(x + w / 2, y + 173, s, 12, TEXT, 700, "middle")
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
    d.store(850, 184, 150, 112, "Upstream", ["one registry"], mono="per instance")
    d.arrow([(200, 244), (272, 244)], "teal", sw=1.8)
    d.arrow([(494, 213), (548, 213)], "grey")
    d.arrow([(494, 270), (520, 270), (520, 299), (548, 299)], "grey")
    d.arrow([(494, 290), (510, 290), (510, 370), (548, 370)], "grey")
    d.arrow([(494, 424), (548, 424)], "grey")
    d.arrow([(494, 196), (520, 196), (520, 160), (818, 160), (818, 232), (848, 232)], "teal", sw=1.8, label="pulls", lpos=(700, 160))
    d.arrow([(384, 446), (384, 492), (925, 492), (925, 298)], "grey", dash=True, label="/readyz asks the registry every time", lpos=(660, 492))
    return d


def sync():
    d = Doc("sync", "Registry sync", "Keep the backup registry holding the same images",
            "One way, adds only. Digests are preserved, so a node can pull the same image from either registry.", 440)
    d.store(40, 190, 200, 120, "Main registry", ["cluster Quay"], "teal", "the authority")
    d.node(380, 170, 280, 160, "quay-virtual-repos-sync", ["Compares both registries, then copies", "what the backup is missing with",
                                                            "skopeo copy --all --preserve-digests."], tone="green", kind="CronJob, weekly and by hand")
    d.store(800, 190, 200, 120, "Backup registry", ["mirror registry"], "violet", "never deleted from")
    d.node(380, 356, 280, 56, "Proxy config.json", kind=None, mono="the list of orgs to sync")
    d.arrow([(240, 250), (378, 250)], "teal", label="reads", lpos=(309, 242))
    d.arrow([(660, 250), (798, 250)], "green", label="adds missing tags", lpos=(729, 242), sw=1.8)
    d.arrow([(520, 356), (520, 332)], "grey")
    codes = [("0", "in sync", "green"), ("1", "run failed", "red"), ("2", "compare found differences", "violet"),
             ("3", "differences remain: flagged, never replaced", "red")]
    for i, (code, s, tone) in enumerate(codes):
        cx = 40 if i % 2 == 0 else 700
        cy = 350 + (i // 2) * 32
        w = d.chip(cx, cy, "exit " + code, tone)
        d.text(cx + w + 8, cy + 14.5, s, 11, TEXT2)
    return d


def lifecycle():
    d = Doc("version-lifecycle", "Operations", "Add a version, then retire the old one",
            "Seven steps, none of which touches the IDMS or drains a node.", 348)
    items = [("Mirror", "New org on both registries, then mirror into the main one."),
             ("Publish", "Add the org to the front of both config files."),
             ("Sync", "Run the sync job by hand."),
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
         ("First sync", "Run the CronJob once by hand."),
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
        d.rect(x, y2, w, 100, fill=t["fill"], stroke=t["stroke"], sw=1.6 if tone != "plain" else 1.2)
        d.badge(x + 20, y2 + 22, i + 5, tone if tone != "plain" else "teal", 10)
        d.text(x + 37, y2 + 26.5, title, 13, TEXT, 600)
        ty = y2 + 48
        for ln in wrap(body, w - 24, 11):
            d.text(x + 14, ty, ln, 11, TEXT2)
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
    d.store(770, 190, 206, 116, "Mirror registry", ["Quay on the same host"], mono=":8443")
    d.node(314, 340, 662, 76, "/etc/quay-virtual-repos/", ["Hot-reloaded: a new config or a renewed certificate is picked up with no restart."],
           kind="Files", mono=["config.json   tls.crt   tls.key   ca-bundle.pem        /etc/sysconfig/quay-virtual-repos"])
    d.arrow([(210, 248), (312, 248)], "violet", label=":8444 TLS", lpos=(260, 240), sw=1.7)
    d.arrow([(594, 248), (768, 248)], "violet", label="pulls, with the node's login", lpos=(681, 240), sw=1.7)
    d.arrow([(210, 383), (262, 383), (262, 290), (312, 290)], "grey", dash=True, label=":8445 metrics", lpos=(262, 336))
    d.arrow([(454, 340), (454, 314)], "grey")
    return d


ALL = [overview, problem, layout, pull_sequence, failover, internals, sync, lifecycle, install_steps, podman_host]

if __name__ == "__main__":
    here = os.path.dirname(os.path.abspath(__file__))
    for fn in ALL:
        doc = fn()
        path = os.path.join(here, doc.name + ".svg")
        with open(path, "w", encoding="utf-8") as f:
            f.write(doc.render())
        print("wrote", os.path.relpath(path))
