#!/usr/bin/env python3
"""Builds the VectorCore TAS operator manual (PDF) from the example config file.

Usage: python3 docs/manual/build.py <repo> <out.pdf>   (or: make manual)
Needs reportlab and the DejaVu fonts (fonts-dejavu-core).

The layout code (styles, settings tables, ladder diagrams, page templates) is
copied from vectorcore-IMS docs/manual/build.py (commit de6530b); the text is
written for the TAS. The settings tables are read from config/tas.example.yaml
and the restart marks from roles/tas/config.go, so they follow the code.
"""
import re
import sys
from pathlib import Path

from reportlab.lib import colors
from reportlab.lib.enums import TA_LEFT
from reportlab.lib.pagesizes import letter
from reportlab.lib.styles import ParagraphStyle
from reportlab.lib.units import inch
from reportlab.pdfbase import pdfmetrics
from reportlab.pdfbase.ttfonts import TTFont
from reportlab.platypus import (BaseDocTemplate, Flowable, Frame, KeepTogether, NextPageTemplate, PageBreak,
                                PageTemplate, Paragraph, Preformatted, Spacer, Table, TableStyle)
from reportlab.platypus.tableofcontents import TableOfContents
from reportlab.graphics.shapes import Drawing, Line, Polygon, Rect, String

REPO = Path(sys.argv[1])
OUT = Path(sys.argv[2])

F = "/usr/share/fonts/truetype/dejavu/"
pdfmetrics.registerFont(TTFont("Sans", F + "DejaVuSans.ttf"))
pdfmetrics.registerFont(TTFont("Sans-Bold", F + "DejaVuSans-Bold.ttf"))
pdfmetrics.registerFont(TTFont("Sans-Oblique", F + "DejaVuSans-Oblique.ttf"))
pdfmetrics.registerFont(TTFont("Mono", F + "DejaVuSansMono.ttf"))
pdfmetrics.registerFont(TTFont("Mono-Bold", F + "DejaVuSansMono-Bold.ttf"))
from reportlab.pdfbase.pdfmetrics import registerFontFamily
registerFontFamily("Sans", normal="Sans", bold="Sans-Bold", italic="Sans-Oblique", boldItalic="Sans-Bold")
registerFontFamily("Mono", normal="Mono", bold="Mono-Bold", italic="Mono", boldItalic="Mono-Bold")

INK = colors.HexColor("#14161a")
MUTE = colors.HexColor("#5b6472")
BLUE = colors.HexColor("#1f5fd6")
AMBER = colors.HexColor("#b86e00")
GREEN = colors.HexColor("#14895a")
GREY = colors.HexColor("#7a8494")
RULE = colors.HexColor("#d5dae1")
TINT = colors.HexColor("#f2f5f9")
NAVY = colors.HexColor("#0e1116")

st = {
    "body": ParagraphStyle("body", fontName="Sans", fontSize=9.5, leading=13.5, textColor=INK, spaceAfter=6),
    "small": ParagraphStyle("small", fontName="Sans", fontSize=8, leading=10.5, textColor=INK),
    "cell": ParagraphStyle("cell", fontName="Sans", fontSize=7.8, leading=10, textColor=INK),
    "cellm": ParagraphStyle("cellm", fontName="Mono", fontSize=7.2, leading=9.2, textColor=INK),
    "cellh": ParagraphStyle("cellh", fontName="Sans-Bold", fontSize=7.8, leading=10, textColor=MUTE),
    "h1": ParagraphStyle("h1", fontName="Sans-Bold", fontSize=20, leading=24, textColor=INK, spaceBefore=0, spaceAfter=10, keepWithNext=1),
    "h2": ParagraphStyle("h2", fontName="Sans-Bold", fontSize=13, leading=16, textColor=INK, spaceBefore=14, spaceAfter=6, keepWithNext=1),
    "h3": ParagraphStyle("h3", fontName="Sans-Bold", fontSize=10.5, leading=13, textColor=BLUE, spaceBefore=10, spaceAfter=4, keepWithNext=1),
    "code": ParagraphStyle("code", fontName="Mono", fontSize=7.3, leading=9.3, textColor=INK, backColor=TINT,
                           borderPadding=(5, 6, 5, 6), spaceBefore=4, spaceAfter=10, leftIndent=6, rightIndent=6),
    "codecont": ParagraphStyle("codecont", fontName="Mono", fontSize=7.3, leading=9.3, textColor=INK, backColor=TINT,
                               borderPadding=(0, 6, 5, 6), spaceBefore=0, spaceAfter=10, leftIndent=6, rightIndent=6),
    "bullet": ParagraphStyle("bullet", fontName="Sans", fontSize=9.5, leading=13.5, textColor=INK, leftIndent=14,
                             bulletIndent=4, spaceAfter=3),
    "cap": ParagraphStyle("cap", fontName="Sans-Oblique", fontSize=8, leading=10.5, textColor=MUTE, spaceAfter=10),
    "toc1": ParagraphStyle("toc1", fontName="Sans-Bold", fontSize=9.5, leading=13, leftIndent=0),
    "toc2": ParagraphStyle("toc2", fontName="Sans", fontSize=8.5, leading=11, leftIndent=16, textColor=MUTE),
}

W, PH = letter
M = 0.75 * inch
FW = W - 2 * M


def esc(s):
    return s.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")


def code_inline(s):
    """`x` in text becomes monospace."""
    out, parts = [], s.split("`")
    for i, p in enumerate(parts):
        out.append(f'<font face="Mono" size="8.6">{esc(p)}</font>' if i % 2 else esc(p))
    return "".join(out)


def P(text, style="body"):
    return Paragraph(code_inline(text), st[style])


def B(items):
    return [Paragraph(code_inline(t), st["bullet"], bulletText="•") for t in items]


class H(Paragraph):
    """A heading that goes into the table of contents."""

    def __init__(self, text, level):
        super().__init__(esc(text), st["h1" if level == 0 else "h2"])
        self.level = level
        self.toc_text = text


# ---------------------------------------------------------------- config parsing

VERSION = "0.3.0"
DATE = "25 December 2026"

COMMON = ["log", "shutdown_timeout", "sip", "transactions", "api"]

# Descriptions for settings whose line in the example file has no comment.
SUPP = {
    "shutdown_timeout": "On stop (SIGTERM), how long the servers get to finish before the program exits.",
    "log": "Logging.",
    "log.file": None,
    "sip": "The SIP listener and its limits.",
    "sip.listen": "The SIP address and port.",
    "sip.max_tcp_connections": "Most TCP connections open at once.",
    "sip.tcp_idle_timeout": "A TCP connection with no traffic for this long is closed.",
    "sip.tcp_connect_timeout": "Longest wait to open a TCP connection to a next hop.",
    "sip.tcp_write_timeout": "Longest wait to write a message on a TCP connection.",
    "transactions": "SIP transaction limits and timers.",
    "transactions.max": "Most SIP transactions held at once.",
    "transactions.t1": "RFC 3261 T1, the round-trip estimate that retransmission timers start from.",
    "transactions.t2": "RFC 3261 T2, the longest retransmission interval.",
    "transactions.t4": "RFC 3261 T4, the longest time a message stays in the network.",
    "transactions.timer_d": "RFC 3261 Timer D: how long a failed INVITE's client transaction waits for retransmitted responses.",
    "transactions.timer_c": "RFC 3261 Timer C: a proxied INVITE with no final response after this is cancelled.",
    "ims": "How the TAS is reached by, and reaches, the IMS core.",
    "ims.dns_timeout": "Longest wait for a DNS answer.",
    "numbering": None,
    "numbering.enabled": "Turns the module on or off. Off: its requests get 503 and the S-CSCF applies the iFC's DefaultHandling.",
    "mmtel.enabled": "Turns the module on or off. Off: its requests get 503 and the S-CSCF applies the iFC's DefaultHandling.",
    "mmtel.cdiv": "Call forwarding (communication diversion, TS 24.604).",
    "mmtel.sh": "How the TAS waits for the HSS, where users' settings are kept (Sh, TS 29.328).",
    "diameter": "The Diameter connections to the HSS (Sh) and the OCS (Ro), directly or through a DRA. Used when mmtel or charging is on.",
    "mmtel.voicemail": "The voicemail system calls are forwarded to, and the forwarding every user gets by default (chapter 7).",
    "xcap": "The XCAP server where phones read and change their own settings (Ut, TS 24.623; chapter 7). Needs mmtel on.",
    "xcap.quirks": "Departures from the specs for real phones (docs/quirks.md).",
    "api": "The management API, the web UI and metrics.",
    "api.read_timeout": "Longest time to read one API request.",
    "api.idle_timeout": "Idle keep-alive connections are closed after this.",
    "announcements": "Messages to callers whose call failed (chapter 7).",
    "announcements.messages": "The messages; the first that matches is played (chapter 7). Each has a `name`; `enabled`; `codes` (SIP) and "
                              "`causes` (Q.850): when the error has a cause and the message lists causes, the cause decides, else the "
                              "code; or, instead of these, `when`: `outgoing-barred` or `no-credit`, a refusal made by the TAS itself; "
                              "`only_if_not_rung`: not when the phone rang; `files`, played one after the other; `times`, how often all "
                              "of them are played. A pause belongs in the file. The example has five messages; the first is shown.",
    "announcements.enabled": "Turns the module on or off. Off: its requests get 503 and the S-CSCF applies the iFC's DefaultHandling.",
    "ussd": "Codes such as `*135#`, answered with a text (chapter 7).",
    "ussd.enabled": "Turns the module on or off. Off: its requests get 503 and the S-CSCF applies the iFC's DefaultHandling.",
    "ussd.codes": "The codes, each with `enabled` (on when it is left out), a `code` (digits, * and #, in quotes) and a `text`. In a text `{number}` is the "
                  "user's own number and `{balance}` what is left on their account.",
    "ussd.balance": "For texts with `{balance}` (chapter 7).",
    "ussd.balance.currency": "The currency your texts name, as its ISO 4217 number (840: USD). An amount in another currency is not shown. 0: no check.",
    "ussd.balance.decimals": "Digits after the point. What is beyond is cut off, not rounded up.",
    "ussd.balance.unavailable": "The text when the OCS does not give the balance.",
    "xcap.gba": "The phones' login with their SIM (chapter 7).",
    "voicemail:ims": "How the voicemail server reaches the IMS core, and from where it takes calls.",
    "voicemail:diameter": "The Diameter connections to the HSS (Sh), directly or through a DRA. Used when hss is on.",
    "voicemail": "The voicemail address, the mailboxes and the recordings.",
    "messages": "Limits of the messages.",
    "access": "Who may listen, and the PIN.",
    "calls": "Limits of the calls.",
    "messages.max_length": "The longest message; then the recording ends.",
    "messages.max_per_mailbox": "Most messages kept for one user; then callers hear that the mailbox is full.",
    "access.pin_max_length": "The longest PIN.",
    "access.pin_min_length": "The shortest PIN.",
    "message_waiting.enabled": "Message waiting over SIP on or off.",
    "message_waiting.sms.enabled": "Message waiting by SMS on or off. Needs the section smsc.",
    "visual_voicemail.enabled": "Visual voicemail on or off. Needs the section smsc.",
    "visual_voicemail.imap.key": "The certificate's private key, a PEM file.",
    "visual_voicemail.imap.max_connections": "Most connections at once.",
    "visual_voicemail.imap.max_per_user": "Most connections of one user.",
    "visual_voicemail.imap.login_timeout": "A connection without a login for this long is closed.",
    "visual_voicemail.imap.idle_timeout": "A logged-in connection without a command for this long is closed.",
    "visual_voicemail.imap.write_timeout": "Longest wait for a phone that does not take what is sent.",
    "smsc.address": "The SMSC's SMPP address and port.",
    "smsc.system_id": "The account's name on the SMSC.",
    "smsc.system_type": "SMPP system_type, if the SMSC wants one.",
    "smsc.connect_timeout": "Longest wait to connect.",
    "smsc.answer_timeout": "Longest wait for an answer of the SMSC.",
    "smsc.reconnect_interval": "Wait before connecting again.",
    "hss.enabled": "Asks the HSS, or not.",
    "hss.answer_timeout": "Longest wait for the HSS.",
    "media": "The audio (RTP).",
    "visual_voicemail.imap": "The IMAP server the phones read the messages from.",
    }
OVR = {"announcements.messages", "ussd.codes", "ussd.balance", "ussd.balance.currency", "ussd.balance.decimals", "ussd.balance.unavailable"}
MOVE_UP = set()

def parse_yaml(path, role=""):
    """Rows of (path, example, description, depth, is_section) in file order."""
    lines = Path(path).read_text().splitlines()
    rows, stack, block = [], [], []
    i = 0
    header_done = False
    while i < len(lines):
        raw = lines[i]
        s = raw.strip()
        if not s:
            block = []
            i += 1
            header_done = True
            continue
        indent = len(raw) - len(raw.lstrip())
        if s.startswith("#"):
            text = s.lstrip("#").strip()
            if not header_done and indent == 0 and not rows:
                i += 1
                continue
            m = re.match(r"^([a-z_]+):\s*(.*?)\s{2,}#\s*(.*)$", text)
            if m and indent > 0:
                # A commented-out alternative.
                parent = ".".join(p for _, p in stack if True)
                rows.append(dict(path=(parent + "." if parent else "") + m.group(1), ex=m.group(2),
                                 desc="Alternative, commented out in the example: " + m.group(3) + ".",
                                 depth=len(stack), section=False, alt=True))
                i += 1
                continue
            if indent >= 20 and rows:  # continuation of an inline comment
                rows[-1]["desc"] += " " + text
            else:
                block.append(text)
            i += 1
            continue
        header_done = True
        m = re.match(r"^(\s*)([a-z_0-9]+):\s*(.*)$", raw)
        if not m:
            i += 1
            continue
        while stack and stack[-1][0] >= indent:
            stack.pop()
        key = m.group(2)
        rest = m.group(3)
        val, inline = split_comment(rest)
        path = ".".join([p for _, p in stack] + [key])
        desc_parts = []
        if block and path in MOVE_UP and rows:
            rows[-1]["desc"] = (rows[-1]["desc"] + " " + " ".join(block)).strip()
            block = []
        is_section = val == ""
        ex = val
        # list children
        j = i + 1
        child_lines = []
        if is_section:
            while j < len(lines):
                r2 = lines[j]
                if not r2.strip():
                    j += 1
                    continue
                ind2 = len(r2) - len(r2.lstrip())
                if ind2 <= indent:
                    break
                child_lines.append((j, r2))
                j += 1
            first = next((r for _, r in child_lines if not r.strip().startswith("#")), "")
            keyed = any(re.match(r"^\s*[a-z_0-9]+:", r) for _, r in child_lines if not r.strip().startswith("#"))
            if first.strip().startswith("-") or (child_lines and not keyed):
                is_section = False
                ex = "\n".join(split_comment(r.rstrip())[0] if not r.strip().startswith("#") else ""
                               for _, r in child_lines).strip("\n")
                ex = "\n".join(l for l in ex.splitlines() if l.strip())
                ex = dedent(ex)
                tail = [split_comment(r)[1] for _, r in child_lines if split_comment(r)[1]]
                if tail:
                    inline = (inline + " " if inline else "") + " ".join(tail)
                i = j - 1
        supp = SUPP[role + ":" + path] if role + ":" + path in SUPP else SUPP.get(path, "")
        parts = [supp] if path in OVR else [supp or "", " ".join(block), inline]
        desc = " ".join(sentence(x) for x in parts if x).strip()
        if path == "announcements.messages":
            ex = ex.split("\n- ")[0]
        rows.append(dict(path=path, ex=ex, desc=desc, depth=len(stack), section=is_section, alt=False))
        block = []
        if is_section:
            stack.append((indent, key))
        i += 1
    return rows


def sentence(t):
    t = t.strip()
    if not t:
        return t
    t = t.rstrip(",")
    value = re.match(r"[a-z_]+:|[a-z]+_[a-z_]+|true\b|false\b", t)  # a value of the setting keeps its spelling
    if t[0].islower() and not value and not t.startswith(("e.g", "http", "hss:", "pcrf:", "psap:", "tel:")):
        t = t[0].upper() + t[1:]
    if t[-1] not in ".:;)!?\"'":
        t += "."
    return t


def dedent(s):
    ls = s.splitlines()
    n = min((len(l) - len(l.lstrip()) for l in ls if l.strip()), default=0)
    return "\n".join(l[n:] for l in ls)


def split_comment(s):
    q = None
    for k, c in enumerate(s):
        if c in "\"'" and (q is None or q == c):
            q = None if q else c
        if c == "#" and q is None and (k == 0 or s[k - 1] in " \t"):
            return s[:k].rstrip(), s[k + 1:].strip()
    return s.rstrip(), ""


def restart_set(role):
    src = (REPO / f"roles/{role}/config.go").read_text()
    common = re.search(r"CommonRestart = \[\]string\{(.*?)\}", (REPO / "internal/config/sections.go").read_text(), re.S).group(1)
    paths = set(re.findall(r'"([a-z_.0-9]+)"', common))
    m = re.search(r"var RestartPaths = (.*?)\n\n", src, re.S)
    paths |= set(re.findall(r'"([a-z_.0-9]+)"', m.group(1)))
    return paths


def needs_restart(path, rs):
    parts = path.split(".")
    return any(".".join(parts[:k]) in rs for k in range(1, len(parts) + 1))


def settings_table(rows, rs, mark_restart=True):
    data = [[Paragraph("Setting", st["cellh"]), Paragraph("Example", st["cellh"]),
             Paragraph("Meaning", st["cellh"]), Paragraph("Restart", st["cellh"])]]
    styles = []
    for r in rows:
        name = r["path"]
        indent = "&nbsp;" * 3 * r["depth"]
        leaf = name.split(".")[-1]
        if r["section"]:
            label = f'{indent}<font face="Mono-Bold">{esc(leaf)}</font>'
            styles.append(("BACKGROUND", (0, len(data)), (-1, len(data)), TINT))
        else:
            label = f'{indent}<font face="Mono">{esc(leaf)}</font>'
        ex = esc(r["ex"]).replace("\n", "<br/>").replace(" ", "&nbsp;") if r["ex"] else ""
        rst = "yes" if (mark_restart and not r["section"] and needs_restart(name, rs)) else ""
        if r["section"] and mark_restart and needs_restart(name, rs) and name in rs:
            rst = "whole section"
        data.append([Paragraph(label, st["cell"]), Paragraph(ex, st["cellm"]),
                     Paragraph(code_inline(r["desc"]), st["cell"]), Paragraph(rst, st["cell"])])
    t = Table(data, colWidths=[1.7 * inch, 1.6 * inch, FW - 1.7 * inch - 1.6 * inch - 0.62 * inch, 0.62 * inch],
              repeatRows=1)
    t.setStyle(TableStyle([
        ("VALIGN", (0, 0), (-1, -1), "TOP"),
        ("LINEBELOW", (0, 0), (-1, 0), 0.8, INK),
        ("LINEBELOW", (0, 1), (-1, -1), 0.25, RULE),
        ("TOPPADDING", (0, 0), (-1, -1), 3), ("BOTTOMPADDING", (0, 0), (-1, -1), 3),
        ("LEFTPADDING", (0, 0), (-1, -1), 4), ("RIGHTPADDING", (0, 0), (-1, -1), 4),
    ] + styles))
    return t


def simple_table(head, rows, widths, mono_first=False):
    data = [[Paragraph(h, st["cellh"]) for h in head]]
    for r in rows:
        data.append([Paragraph(code_inline(c) if not (mono_first and k == 0) else f'<font face="Mono">{esc(c)}</font>',
                               st["cell"]) for k, c in enumerate(r)])
    t = Table(data, colWidths=widths, repeatRows=1, spaceAfter=8)
    t.setStyle(TableStyle([
        ("VALIGN", (0, 0), (-1, -1), "TOP"),
        ("LINEBELOW", (0, 0), (-1, 0), 0.8, INK),
        ("LINEBELOW", (0, 1), (-1, -1), 0.25, RULE),
        ("TOPPADDING", (0, 0), (-1, -1), 3), ("BOTTOMPADDING", (0, 0), (-1, -1), 3),
        ("LEFTPADDING", (0, 0), (-1, -1), 4), ("RIGHTPADDING", (0, 0), (-1, -1), 4),
    ]))
    return t


# ---------------------------------------------------------------- ladder diagrams

KIND = {"sip": (BLUE, None), "dia": (AMBER, None), "http": (GREEN, None), "media": (GREY, (3, 2)), "ctl": (MUTE, (1, 2))}


OURS = ("TAS", "Voicemail")  # shaded in the ladders


class Ladder(Flowable):
    """A SIP ladder diagram. msgs: (from, to, label, kind) or ("note", col, text)."""

    def __init__(self, cols, msgs, row=17):
        super().__init__()
        self.cols, self.msgs, self.row = cols, msgs, row
        self.width = FW
        self.height = 34 + row * len(msgs) + 8

    def wrap(self, aw, ah):
        return self.width, self.height

    def draw(self):
        c = self.canv
        n = len(self.cols)
        gap = self.width / n
        xs = [gap * (k + 0.5) for k in range(n)]
        top = self.height - 4
        c.setFont("Sans-Bold", 7.6)
        for x, name in zip(xs, self.cols):
            bw = min(gap - 6, 78)
            c.setFillColor(colors.HexColor("#e9eef6") if name in OURS else TINT)
            c.setStrokeColor(BLUE if name in OURS else RULE)
            c.roundRect(x - bw / 2, top - 20, bw, 18, 3, stroke=1, fill=1)
            c.setFillColor(INK)
            c.drawCentredString(x, top - 14, name)
        c.setStrokeColor(RULE)
        c.setLineWidth(0.8)
        for x in xs:
            c.line(x, top - 20, x, 4)
        y = top - 34
        for m in self.msgs:
            if m[0] == "note":
                _, col, text = m
                x = xs[self.cols.index(col)]
                c.setFont("Sans-Oblique", 6.8)
                tw = c.stringWidth(text, "Sans-Oblique", 6.8)
                left = x + 4 if x + 4 + tw < self.width else x - 4 - tw
                c.setFillColor(colors.white)
                c.rect(left - 2, y - 3, tw + 4, 10, stroke=0, fill=1)
                c.setFillColor(MUTE)
                c.drawString(left, y, text)
                y -= self.row
                continue
            a, b, label, kind = m
            x1, x2 = xs[self.cols.index(a)], xs[self.cols.index(b)]
            col, dash = KIND[kind]
            c.setStrokeColor(col)
            c.setFillColor(col)
            c.setLineWidth(1.1)
            c.setDash(*dash) if dash else c.setDash()
            d = 1 if x2 > x1 else -1
            c.line(x1, y, x2 - d * 4, y)
            c.setDash()
            if kind != "media":
                p = c.beginPath()
                p.moveTo(x2, y)
                p.lineTo(x2 - d * 6, y + 2.6)
                p.lineTo(x2 - d * 6, y - 2.6)
                p.close()
                c.drawPath(p, stroke=0, fill=1)
            c.setFont("Sans", 6.9)
            span = abs(x2 - x1) - 6
            text = label
            while c.stringWidth(text, "Sans", 6.9) > max(span, 40) and len(text) > 4:
                text = text[:-2]
            if text != label:
                text = text.rstrip() + "…"
            c.setFillColor(INK)
            c.drawCentredString((x1 + x2) / 2, y + 3, text)
            y -= self.row


def ladder_h(head, *a):
    return ladder(*a, head=head)


def ladder(title, cols, msgs, caption, head=None):
    return KeepTogether(([head] if head else []) + [Paragraph(esc(title), st["h3"]), Ladder(cols, msgs),
                                                     Paragraph(code_inline(caption), st["cap"])])


# ---------------------------------------------------------------- overview drawing

def overview_drawing():
    """Where the TAS sits: behind the S-CSCF, reached over ISC."""
    H_ = 250
    d = Drawing(FW, H_)
    sx = FW / 1160.0
    sy = H_ / 560.0

    def X(v): return v * sx

    def Y(v): return H_ - v * sy

    nodes = [("Phones", 90, 280, 0), ("P-CSCF", 290, 280, 0), ("I-CSCF", 520, 110, 0), ("S-CSCF", 520, 280, 0),
             ("HSS", 760, 110, 0), ("MGCF / trunk", 520, 450, 0), ("Browser", 1040, 450, 0)]
    edges = [((165, 280), (215, 280), BLUE, "Gm", (190, 268)),
             ((365, 280), (445, 280), BLUE, "Mw", (405, 268)),
             ((520, 253), (520, 137), BLUE, "Mw", (535, 200)),
             ((595, 110), (685, 110), AMBER, "Cx", (640, 98)),
             ((595, 262), (685, 128), AMBER, "Cx", (650, 205)),
             ((595, 280), (775, 280), BLUE, "ISC", (685, 268)),
             ((520, 307), (520, 423), BLUE, "calls out", (555, 370)),
             ((1040, 423), (1040, 357), GREEN, "HTTP", (1065, 395)),
             # The phones' own settings (XCAP, Ut): HTTP straight to the TAS, below the core.
             ((90, 307), (90, 530), GREEN, "", None),
             ((90, 530), (880, 530), GREEN, "XCAP (HTTP)", (300, 518)),
             ((880, 530), (880, 357), GREEN, "", None)]
    # The TAS, with its modules inside.
    d.add(Rect(X(780), Y(355), X(380), 150 * sy, rx=6, ry=6, fillColor=colors.HexColor("#e9eef6"),
               strokeColor=BLUE, strokeWidth=1.2))
    d.add(String(X(970), Y(232), "VectorCore TAS", fontName="Sans-Bold", fontSize=8, fillColor=INK, textAnchor="middle"))
    for (t, x) in [("numbering", 850), ("mmtel", 970), ("web UI, API", 1090)]:
        d.add(Rect(X(x) - X(52), Y(320), X(104), 50 * sy, rx=3, ry=3, fillColor=colors.white, strokeColor=BLUE,
                   strokeWidth=0.8))
        d.add(String(X(x), Y(300), t, fontName="Sans", fontSize=6.8, fillColor=INK, textAnchor="middle"))
    d.add(String(X(970), Y(342), "users' settings: in the HSS (Sh)", fontName="Sans-Oblique", fontSize=6.3, fillColor=MUTE,
                 textAnchor="middle"))
    d.add(String(X(400), Y(25), "VectorCore IMS (separate programs)", fontName="Sans-Bold", fontSize=7, fillColor=MUTE))
    d.add(Rect(X(215), Y(330), X(475), 290 * sy, rx=6, ry=6, fillColor=None, strokeColor=colors.HexColor("#b9c6da"),
               strokeDashArray=(3, 3)))
    for (a, b, col, lab, lp) in edges:
        d.add(Line(X(a[0]), Y(a[1]), X(b[0]), Y(b[1]), strokeColor=col, strokeWidth=1.2))
        if lab:
            d.add(String(X(lp[0]), Y(lp[1]), lab, fontName="Sans", fontSize=6.8, fillColor=col, textAnchor="middle"))
    for (t, x, y, ours) in nodes:
        w, h = 150 * sx, 54 * sy
        d.add(Rect(X(x) - w / 2, Y(y) - h / 2, w, h, rx=3, ry=3, fillColor=colors.white,
                   strokeColor=colors.HexColor("#9aa4b2"), strokeWidth=0.8))
        d.add(String(X(x), Y(y) - 3, t, fontName="Sans-Bold", fontSize=7.5, fillColor=INK, textAnchor="middle"))
    return d

# ---------------------------------------------------------------- document

class Doc(BaseDocTemplate):
    def __init__(self, fn):
        super().__init__(fn, pagesize=letter, leftMargin=M, rightMargin=M, topMargin=0.8 * inch, bottomMargin=0.8 * inch,
                         title="VectorCore TAS Operator Manual", author="VectorCore", subject="Telephony application server: settings, services, call flows, iFCs")
        fr = Frame(M, 0.8 * inch, FW, PH - 1.6 * inch, id="f")
        self.addPageTemplates([PageTemplate("cover", [Frame(0, 0, W, PH, id="c", leftPadding=0, rightPadding=0,
                                                            topPadding=0, bottomPadding=0)], onPage=self.cover),
                               PageTemplate("body", [fr], onPage=self.page)])

    def cover(self, c, doc):
        c.saveState()
        c.setFillColor(NAVY)
        c.rect(0, 0, W, PH, stroke=0, fill=1)
        c.setFillColor(colors.HexColor("#4c8dff"))
        c.rect(M, PH - 2.9 * inch, 0.9 * inch, 4, stroke=0, fill=1)
        c.setFillColor(colors.white)
        c.setFont("Sans-Bold", 34)
        c.drawString(M, PH - 3.6 * inch, "VectorCore TAS")
        c.setFont("Sans", 20)
        c.drawString(M, PH - 4.05 * inch, "Operator manual")
        c.setFillColor(colors.HexColor("#c3cad6"))
        c.setFont("Sans", 11)
        y = PH - 4.7 * inch
        for line in ["The telephony application server of the VectorCore IMS",
                     "Settings, the web UI, local numbering and call forwarding,",
                     "the voicemail server, call flows and initial filter criteria (iFC)"]:
            c.drawString(M, y, line)
            y -= 16
        c.setFont("Sans", 9)
        c.setFillColor(colors.HexColor("#8b95a7"))
        c.drawString(M, 1.3 * inch, f"Version {VERSION} (alpha), {DATE}. Written from the example config file and the code;")
        c.drawString(M, 1.3 * inch - 13, "behaviour follows 3GPP Release 17 (TS 24.229 V17.19.0, TS 24.604 V17.0.0 and docs/specs.md).")
        c.restoreState()

    def page(self, c, doc):
        c.saveState()
        c.setFont("Sans", 7.5)
        c.setFillColor(MUTE)
        c.drawString(M, 0.5 * inch, "VectorCore TAS operator manual")
        c.drawRightString(W - M, 0.5 * inch, str(doc.page))
        c.setStrokeColor(RULE)
        c.line(M, 0.62 * inch, W - M, 0.62 * inch)
        c.restoreState()

    def afterFlowable(self, f):
        if isinstance(f, H):
            key = "h%d" % id(f)
            self.canv.bookmarkPage(key)
            self.canv.addOutlineEntry(f.toc_text, key, level=f.level, closed=f.level > 0)
            self.notify("TOCEntry", (f.level, f.toc_text, self.page, key))


def ex_file(role):
    return REPO / f"config/{role}.example.yaml"


story = [Spacer(1, 1), NextPageTemplate("body"), PageBreak()]
toc = TableOfContents()
toc.levelStyles = [st["toc1"], st["toc2"]]
story += [Paragraph("Contents", st["h1"]), toc, PageBreak()]

# 1 Overview -------------------------------------------------------
story += [H("1  Overview", 0)]
story += [P("VectorCore TAS is the telephony application server of the VectorCore IMS, written in Go. It sits behind the "
            "S-CSCF and is reached over ISC, like any application server: the S-CSCF sends it the requests that the "
            "initial filter criteria (iFC) in each user's profile select. It is one program with one config file, a web "
            "UI and a REST API. The voicemail server is a second program, with its own config file and web pages "
            "(chapter 11). It is alpha software: the module table below says what is tested where.")]
story += [overview_drawing(),
          P("The TAS (shaded) talks SIP only with the S-CSCF (blue). Users' settings are kept in the HSS as Sh repository "
            "data (TS 29.364), reached over Diameter, directly or through a DRA. The web UI and API (green) are for the "
            "operator. Phones also reach the TAS directly, over HTTP, to read and change their own settings (XCAP, "
            "chapter 7).", "cap")]
story += [H("Modules", 1)]
story += [P("The TAS is made of modules. Each has its own on/off setting and its own iFC, so each can be given to "
            "different users and fail in its own way (DefaultHandling).")]
story += [simple_table(["Module", "Side", "Does", "State"], [
    ["numbering", "Originating", "Turns a number dialled in local format (`5551234;phone-context=...`) into an "
                                 "international number or a service URI (TS 23.228 §4.2.2, TS 24.229 §5.7.1.7).",
     "Built; works in the lab."],
    ["mmtel", "Both", "MMTel supplementary services (TS 24.173). So far call forwarding (CDIV, TS 24.604): always, "
                             "busy, no answer, not reachable, not logged in; voicemail as the default target; barring "
                      "(TS 24.611); call waiting (TS 24.615); conference calls (CONF, TS 24.605).",
     "Built; these work in the lab (forwarding, barring, call waiting 2026-12-22; merging calls 2026-12-23)."],
    ["xcap", "Phones", "The phones' own settings over Ut (XCAP, TS 24.623): call forwarding, call waiting, "
                       "Show My Caller ID. HTTP, not ISC.",
     "Built; works in the lab with an iPhone (2026-12-22), with the SIM login too (2026-12-24)."],
    ["charging", "Originating, forwarding", "Online charging (Ro, TS 32.299): asks the OCS before the call goes on, and ends the "
                                            "call when the credit is used up (chapter 7).",
     "Built; works in the lab with CGRateS (2026-12-23)."],
    ["announcements", "Originating", "Plays a message to a caller whose call failed, before the error (TS 24.628; chapter 7).",
     "Built; not yet tried in the lab."],
    ["ussd", "Originating", "Answers codes such as `*135#` with a text (USSD over IMS, TS 24.390; chapter 7).",
     "Built; not yet tried in the lab."],
    ["cnam", "Terminating", "The caller's name on incoming calls from outside the network.", "Planned."],
], [1.05 * inch, 0.85 * inch, FW - 1.05 * inch - 0.85 * inch - 1.5 * inch, 1.5 * inch], mono_first=True)]
story += [H("How a request finds its module", 1)]
story += [P("Each module has its own `ServerName` in the iFC, told apart by a `module` URI parameter, for example "
            "`sip:tas.ims.example.net:5060;module=numbering`. The S-CSCF puts that URI on top of Route (TS 24.229 "
            "§5.4.3.2 step 5 a)); the TAS reads the module from it. Chapter 9 has the iFCs.")]
story += B([
    "A request for a module must come from an address in `ims.trusted` (the S-CSCFs); from anywhere else it gets 403.",
    "A request for a module that is off, or unknown, gets 503, so the S-CSCF applies the iFC's DefaultHandling.",
    "A request without a module (for example an OPTIONS keep-alive) is answered by the TAS itself: 200 for OPTIONS, "
    "405 or 501 for anything else.",
    "The modules read the session case from P-Served-User (`sescase=orig` or `term`, RFC 5502). The S-CSCF must send "
    "it: in vectorcore-IMS, `isc.served_user_params: true`. Without it, requests are passed on unchanged.",
])
story += [H("Proxy, not B2BUA", 1)]
story += [P("Apart from conference calls and charged calls, the modules act as a SIP proxy (TS 24.229 §5.7.4): the request goes back to the S-CSCF on the Route it "
            "came with, holding the S-CSCF's dialog token (`odi`), and the S-CSCF continues with the next iFC. The TAS "
            "keeps no call after the INVITE transaction ends and does not record-route. In a conference the TAS is an end "
            "point instead: every party has a call of its own with it (TS 24.147 §5.3.2). A charged call passes the TAS as a B2BUA (§5.7.5), "
            "because a proxy cannot end a call: it stays in the call until its end. Hiding the forwarding user "
            "from the target needs a B2BUA, which is not built yet.")]
story += [PageBreak()]

# 2 Installing and running -------------------------------------------
story += [H("2  Installing and running", 0)]
story += [H("Building", 1)]
story += [Preformatted("make build      # bin/tas and bin/voicemail, with the committed web UI (no Node needed)\n"
                       "make test       # gofmt, go vet, tests with the race detector\n"
                       "make web        # rebuild the web UI (needs Node): API types, UI tests, web/dist\n"
                       "make manual     # this manual (needs Python with reportlab)", st["code"])]
story += [P("Go 1.26 is needed. The binary takes `-c <file>` (config), `-d` (also log to the console), `-v` (version) "
            "and `-openapi` (print the API description). SIGINT or SIGTERM stops it within `shutdown_timeout`.")]
story += [Preformatted("bin/tas -c /etc/vectorcore/tas.yaml -d", st["code"])]
story += [P("There is no systemd unit in the repository yet. With `mmtel` on, the TAS connects to the Diameter peers "
            "in `diameter.peers` at start and keeps retrying; until one is open, users' settings cannot be read and "
            "calls go on without them (chapter 10).")]
story += [H("Config file rules", 1)]
story += B([
    "Every setting is required; there are no hidden defaults. A missing or invalid value stops the program at start "
    "and every problem is reported at once.",
    "Durations are written with a unit: `500ms`, `5s`, `2m`.",
    "Addresses are IP:port. `sip.listen` is one address, not 0.0.0.0, because it goes into headers.",
    "The example file uses documentation addresses (192.0.2.0/24) and example.net names: replace them all.",
    "Timers and limits in the example are local choices unless a comment names the spec they come from.",
])
story += [H("Changing settings while running", 1)]
story += [P("The Settings page of the web UI edits the config file. Saving checks the whole file, keeps the old one as "
            "`<file>.bak`, writes only the changed values (comments and layout stay), re-reads the file and puts in use "
            "what can be without a restart. SIGHUP does the same for a file edited by hand. Settings marked “yes” in "
            "the Restart column of chapters 3 and 4 take effect only after a restart; the page says when one is needed. "
            "The `api` section cannot be changed from the page. Numbering rules and the call forwarding defaults apply "
            "to the next call.")]
story += [P("The API and the web UI have no login yet. Anyone who reaches `api.listen` can change the settings and "
            "every user's call forwarding, and end conferences. Keep it on 127.0.0.1 or a management network.")]
story += [H("Management API", 1)]
story += [P("All under `api.listen`. The full description (OpenAPI 3.1) is at `/api/v1/openapi.json` and from `tas -openapi`.")]
story += [simple_table(["Path", "Method", "What"], [
    ["/api/v1/health", "GET", "Liveness"],
    ["/api/v1/status", "GET", "Counters and module state shown on the overview page"],
    ["/api/v1/logs", "GET", "The most recent log records (`log.recent` of them)"],
    ["/api/v1/settings", "GET, PUT", "Reads the config file; saves it"],
    ["/api/v1/simservs/{user}", "GET, PUT, DELETE", "One user's settings document (chapter 7). PUT and DELETE take If-Match"],
    ["/api/v1/simservs/{user}/try", "POST", "What call forwarding would do for a call to the user, without a call"],
    ["/api/v1/simservs/{user}/try-barring", "POST", "Whether a call to or from the user would be barred, without a call"],
    ["/api/v1/conferences", "GET", "The conferences in progress, their parties and the audio of each"],
    ["/api/v1/conferences/{id}", "DELETE", "Ends a conference: every party is hung up"],
    ["/api/v1/charging", "GET", "The charged calls in progress: who pays, to where, the time allowed so far"],
    ["/metrics", "GET", "Prometheus metrics: `tas_requests_total`, `tas_options_total`, `tas_rejected_total`, "
                        "`tas_numbering_translated_total`, `tas_numbering_not_translated_total`, "
                        "`tas_cdiv_diverted_total`, `tas_cdiv_refused_total`, `tas_barring_icb_rejected_total`, `tas_barring_acr_rejected_total`, `tas_barring_ocb_rejected_total`, `tas_cw_calls_waiting_total`, "
                        "`tas_conferences`, `tas_conferences_created_total`, `tas_conference_requests_refused_total`, "
                        "`tas_conference_parties_joined_total`, `tas_conference_parties_not_joined_total`, `tas_xcap_requests_total`, "
                        "`tas_xcap_changes_total`, `tas_xcap_errors_total{kind}`, `tas_xcap_logged_in`, `tas_xcap_challenges_total`, `tas_xcap_bad_logins_total`, "
                        "`tas_xcap_not_owner_total`, `tas_announcements`, `tas_announcements_played_total{message}`, "
                        "`tas_announcements_stopped_total`, `tas_announcements_not_ready_total`, `tas_announcements_skipped_total`, "
                        "`tas_announcements_no_media_total`, `tas_ussd_answered_total`, `tas_ussd_refused_total`, `tas_ussd_failed_total`, `tas_charging_calls`, `tas_charging_calls_total`, `tas_charging_refused_total`, "
                        "`tas_charging_stopped_total`, `tas_charging_uncharged_total`, `tas_charging_ocs_failures_total`, "
                        "`tas_charging_ocs_last_answer_timestamp_seconds`, `tas_sip_*`, `tas_build_info`"],
], [1.75 * inch, 1.0 * inch, FW - 2.75 * inch], mono_first=True)]
story += [P("`{user}` is a public user identity, URL-encoded: `tel:+15550100`, `sip:+15550100@ims.example.net` or "
            "`sip:alice@ims.example.net`. The SIP and tel forms of one telephone number name the same settings "
            "(stored under `tel:+15550100`).")]
story += [PageBreak()]

# 3 Common sections ----------------------------------------------------
rows = parse_yaml(ex_file("tas"), "tas")
rs = restart_set("tas")
story += [H("3  Common settings", 0)]
story += [P("These sections are the same in every VectorCore program (the IMS core's CSCFs have them too). The Restart "
            "column shows settings put in use only at start.")]
story += [settings_table([r for r in rows if r["path"].split(".")[0] in COMMON], rs)]
story += [PageBreak()]

# 4 TAS sections -------------------------------------------------------
story += [H("4  TAS settings", 0)]
story += [P("The `ims` section says how the TAS meets the core; `numbering`, `mmtel`, `charging`, `ussd` and `announcements` are the modules.")]
story += [settings_table([r for r in rows if r["path"].split(".")[0] not in COMMON], rs)]
story += [H("Notes", 1)]
story += B([
    "`ims.names` must hold the host of every iFC `ServerName` that points at this TAS, unless the ServerName uses "
    "the address of `sip.listen`. A port in the ServerName must be the port of `sip.listen`. A top Route entry that "
    "names neither is not taken as ours.",
    "`ims.dns_server` must resolve the S-CSCF's host name in Route: the request goes back that way.",
    "`ims.trusted` is required when a module is on. List every S-CSCF.",
    "`ims.ioi` adds a type 3 `orig-ioi` to requests and `term-ioi` to responses in P-Charging-Vector (TS 24.229 §4.5.4).",
    "`numbering.rules` are tried in order; the first enabled rule that matches is used. A rule with `{caller_area}` "
    "is skipped when the caller's number gives no area code.",
    "`mmtel.sh` and the `diameter` section are read at start only. Users' settings are in the HSS, so the TAS holds "
    "nothing that needs a backup. The HSS must allow the TAS's realm (`diameter.local_realm`) on Sh: in vectorcore-hss, "
    "its own `OriginRealm` or a realm in `ShAuthorizedRealms` (not `SLhAuthorizedRealms`); otherwise every read gets "
    "5102.",
    "`xcap` serves the phones (chapter 7). `xcap.listen` must be where the phones' XCAP host name points (DNS); "
    "port 80 needs root or `CAP_NET_BIND_SERVICE`. With `xcap.authentication: none` only `xcap.allowed_sources` limits who "
    "may change settings, so list only the phones' address ranges; with `gba` each phone also logs in.",
    "`mmtel.home_domain` is the host given to a telephone number when the forwarded request needs a SIP URI "
    "(`tel:+15550111` becomes `sip:+15550111@<home_domain>;user=phone`).",
])
story += [PageBreak()]

# 5 Web UI --------------------------------------------------------------
story += [H("5  The web UI", 0)]
story += [P("The web UI is served at `/` on `api.listen`, by the same program; it uses the API above. Pages:")]
story += [simple_table(["Page", "Shows"], [
    ["Overview", "Requests, numbers translated, calls forwarded and refused at the limit, messages refused, announcements played, USSD codes; SIP traffic "
                 "per second (collected while the page is open); which modules are on; the newest log records. "
                 "“All counters” opens every counter."],
    ["Forwarding and barring", "Each user's forwarding, barring and call waiting, as forms or as the XML document; “Try a call”. See below."],
    ["Conferences", "The conferences in progress, updated every 2 s: who is in each, connected or on hold, the codec, and "
                    "the audio packets. “No audio arriving” marks a connected party that sent nothing since the last "
                    "update: normal while they are quiet (phones may stop sending in silence), a fault if it stays while they speak. “End conference” hangs up everybody."],
    ["Charging", "Calls charged, refused, ended by charging and gone on uncharged; whether the OCS answers; the charged calls in "
                 "progress, updated every 2 s, with who pays, the time and the time allowed so far."],
    ["Settings", "The config file as a form, with the meaning of each setting and the restart marks."],
    ["Logs", "The newest `log.recent` records, newest first, updated every 2 s. A filter box (words in the message or "
             "the fields, for example a Call-ID) and a “Call forwarding only” button."],
], [1.2 * inch, FW - 1.2 * inch])]
story += [H("Setting a user's call forwarding", 1)]
story += B([
    "Type the number (`+15550100`) or a SIP URI and choose Open. Users opened are listed on the left, in this window only: "
    "the HSS cannot list its users.",
    "Tick a kind of forwarding and type the number to forward to: `+<country code><number>`, or a `tel:` or `sip:` "
    "URI. Choose Save. The next call uses it.",
    "Unticking keeps the rule in the document with `rule-deactivated`, as phones do; Remove takes it out.",
    "“Call forwarding on” switches the whole service; off keeps the rules.",
    "No-reply time: 5 to 180 seconds, or empty for `mmtel.cdiv.no_reply_timer`.",
    "The XML tab shows the document as stored; a document can be pasted there, for example one a phone sent. Rules "
    "the form cannot show (other conditions, a second rule of one kind) are listed and kept as they are.",
    "If the settings changed since the page read them (another window, or the phone over XCAP), Save is refused; "
    "Reload shows the new ones.",
])
story += [H("Setting a user's barring", 1)]
story += B([
    "Open the user and choose the Barring tab. Tick what to bar and choose Save; the next call uses it.",
    "“Incoming barring on” and “Outgoing barring on” switch each side; off keeps the rules.",
    "The two “when roaming” choices bar nothing yet: the TAS does not know when a user is roaming.",
    "Other rules, such as one for a single number, are listed and kept; edit them in the XML tab.",
    "“Try a call” on this tab takes the caller's number, or the number as the user would dial it, and says whether the "
    "call is barred, by which rule and with which answer.",
])
story += [H("Try a call", 1)]
story += [P("On the Forwarding tab, “Try a call” asks the TAS what it would do with a call to this user at a chosen moment: "
            "when the call arrives, when the phone answers busy, when nobody answers in time, or when the phone cannot "
            "be reached; the user registered or not, the caller anonymous or not, audio or video. The answer comes from "
            "the same code as a real call: the rule chosen, the cause, and the exact Request-URI of the forwarded "
            "INVITE, after the numbering rules. No call is made. It uses the saved settings, not unsaved changes.")]
story += [PageBreak()]

# 6 Local numbering ----------------------------------------------------
story += [H("6  Local numbering", 0)]
story += [P("Phones send a number dialled without a country code as a tel URI with a `phone-context`, for example "
            "`tel:5551234;phone-context=ims.example.net`. TS 23.228 §4.2.2 gives the translation of such numbers to an "
            "application server in the home network, reached by an originating iFC. This module is that server.")]
story += [H("What it does with a request", 1)]
story += B([
    "Only initial requests of the originating case (`sescase=orig`) are looked at; everything else is passed on.",
    "The number is classified (TS 24.229 §5.7.1.7.1): a `phone-context` in `home_domains` makes it home-local; an "
    "operator prefix in `prefixes` can say home-local or geo-local (`on_conflict` decides when they disagree); a number "
    "with neither gets `default_class`.",
    "A home-local number is matched against `rules`, in order, on its digits with separators removed. The first match "
    "gives the new Request-URI: `{number}` is the digits, `{caller_area}` the caller's area code (from `caller_area` "
    "on the caller's own number).",
    "A rule with `service_access_number: true` (for example 411) adds `cause=380` to the new URI and a History-Info "
    "entry for the dialled number (TS 24.229 §5.7.1.22).",
    "A number no rule translates, a geo-local number, or one of another network is passed on with the Request-URI "
    "unchanged (operator decision; §5.7.1.7.2 allows either). The S-CSCF then routes it as it would without the TAS.",
    "Emergency numbers never reach the TAS: the P-CSCF sends them to the E-CSCF. Codes that change a service must be "
    "kept away from this module by iFC priority (§5.7.1.7.1 NOTE 2).",
])
story += [simple_table(["Dialled", "Rule (example file)", "New Request-URI"], [
    ["tel:5550100123;phone-context=ims.example.net", "ten-digit", "tel:+15550100123"],
    ["tel:15550100123;phone-context=ims.example.net", "eleven-digit", "tel:+15550100123"],
    ["tel:5550123;phone-context=ims.example.net", "seven-digit (off in the example)", "unchanged; on: tel:+1<caller's area>5550123"],
    ["tel:411;phone-context=ims.example.net", "directory-assistance (off)", "unchanged; on: sip:directory@...;cause=380"],
    ["tel:+15550100123", "none: already international", "unchanged"],
], [2.6 * inch, 1.7 * inch, FW - 4.3 * inch])]
story += [P("The log says `local numbering: translated` with the rule, the dialled Request-URI (`from`) and the new "
            "one (`to`), or `passed on unchanged` with the reason and the dialled Request-URI. `sip.trace` shows whole "
            "messages when needed.")]
story += [PageBreak()]

# 7 Call forwarding ----------------------------------------------------
story += [H("7  Call forwarding (CDIV)", 0)]
story += [P("The `mmtel` module forwards terminating calls by each user's own rules (TS 24.604, communication "
            "diversion). GSMA IR.92 makes the five kinds below mandatory for a VoLTE network.")]
story += [simple_table(["Kind", "When", "Condition in the rule", "cause="], [
    ["CFU, always", "As soon as the call arrives.", "none", "302"],
    ["CFB, busy", "The phone answers 486 (busy, or the user rejects the call).", "busy", "486"],
    ["CFNR, no answer", "The phone rings for the no-reply time; the TAS cancels it with Reason SIP;cause=408. Also on a "
                        "480 with Q.850 cause 19.", "no-answer", "408"],
    ["CFNRc, not reachable", "No answer at all, or 408, 500 or 503 before the phone rang. Never for an unregistered "
                             "user: that is CFNL (TS 24.604 §4.9.1.3 NOTE 2).", "not-reachable", "503"],
    ["CFNL, not logged in", "The user is not registered (P-Served-User regstate=unreg). Needs the iFC of chapter 9 "
                            "and vectorcore-IMS 5b3975d or later.", "not-registered", "404"],
], [1.25 * inch, FW - 1.25 * inch - 1.15 * inch - 0.55 * inch, 1.15 * inch, 0.55 * inch])]
story += [H("The user's settings", 1)]
story += [P("Each user's settings are a simservs XML document (TS 24.623 §6.2), the same document a phone writes over "
            "XCAP. The rules (TS 24.604 §4.9, RFC 4745) are checked in order and the first that matches is used. A "
            "rule's conditions are ANDed; besides the event, a rule may test `media` (audio, video), `anonymous`, "
            "`not-registered`, `validity` and `rule-deactivated`. Any other condition is false, so such a rule never "
            "applies. Empty actions, or a forward-to without a target, mean no forwarding. Example:")]
story += [Preformatted("""<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap"
          xmlns:cp="urn:ietf:params:xml:ns:common-policy">
  <communication-diversion active="true">
    <NoReplyTimer>25</NoReplyTimer>
    <cp:ruleset>
      <cp:rule id="CFB">
        <cp:conditions><busy/></cp:conditions>
        <cp:actions><forward-to><target>tel:+15550111</target></forward-to></cp:actions>
      </cp:rule>
      <cp:rule id="CFNR">
        <cp:conditions><no-answer/></cp:conditions>
        <cp:actions><forward-to><target>tel:+15550122</target></forward-to></cp:actions>
      </cp:rule>
    </cp:ruleset>
  </communication-diversion>
</simservs>""", st["code"])]
story += [P("Settings are made by the phone over XCAP (below), on the web UI, or with "
            "`PUT /api/v1/simservs/{user}`; all three change the same document in the HSS. A target in local format "
            "(`tel:5550111;phone-context=...`, as an iPhone stores it) is translated by the numbering rules, with the "
            "forwarding user's area code.")]
story += [H("Communication barring", 1)]
story += [P("The same module bars calls (TS 24.611), before forwarding. Barring is set by the operator on the web UI or "
            "the API and kept in the HSS; phones cannot change it. Every rule is looked at: a call is barred when a "
            "rule matches, unless another matching rule allows it.")]
story += [simple_table(["Barring", "Condition in the rule", "Answer"], [
    ["All incoming calls", "none", "603"],
    ["Anonymous callers", "anonymous", "433"],
    ["All outgoing calls", "none", "603"],
    ["International calls", "international", "603"],
    ["International calls except to the home country", "international-exHC (the same as international for now)", "603"],
    ["When roaming", "roaming (always false for now)", "-"],
], [2.6 * inch, FW - 3.4 * inch, 0.8 * inch])]
story += B([
    "Outgoing barring needs the originating mmtel iFC (chapter 9). It also applies to the number the user forwards "
    "calls to: the caller then gets 603. The voicemail address `mmtel.voicemail.uri` is always allowed there.",
    "`mmtel.barring.emergency`: numbers and service URNs that are never barred. Both lists are required.",
    "`mmtel.barring.home_country_code`: a number with another country code is international; for \"1\" the whole of +1 "
    "(US, Canada, Caribbean) is home. `international_prefixes` (\"011\") finds international numbers that arrive as dialled.",
    "`mmtel.barring.authorized_when_absent`: whether a user without an operator part in the HSS may have barring set.",
    "If the HSS cannot be asked in time, the call goes on as if nothing were barred.",
])
story += [H("Call waiting", 1)]
story += [P("The phone does call waiting itself (GSMA IR.92). When its ringing answer says that the call is waiting "
            "(`Alert-Info: <urn:alert:service:call-waiting>`), the TAS removes that before the caller sees it, unless the "
            "user's operator part in the HSS or `mmtel.communication_waiting.notify_caller` says callers are told "
            "(TS 24.615 §4.5.5.2.3)."),
          P("With call waiting off, the phone rejects a second call. The user switches it on the phone, which "
            "stores it over XCAP; the Call waiting tab of the Forwarding and barring page shows and changes the same setting. "
            "A change made on that page works only if the phone reads it and follows it.")]
story += [H("Conference calls", 1)]
story += [P("A user in two calls merges them on the phone (TS 24.605, GSMA IR.92). The phone calls "
            "`sip:mmtel@conf-factory.<home domain>`; the TAS answers, mixes the audio itself and brings the other parties in "
            "one by one. Section `mmtel.conference`; off by default. The core needs no setup beyond the filter that already "
            "sends the user's own calls to the MMTel module."),
          P("The TAS sends and receives audio (RTP) for conferences at `media_address`, on the UDP ports from `port_min` to "
            "`port_max`, two for each party: open them in the firewall toward the P-CSCF's media relay. It uses G.722 (HD) "
            "and G.711, so the media relay must convert the phones' AMR and AMR-WB."),
          P("Only the user who made the conference adds and removes parties. A call to a number that this user's outgoing "
            "barring bars is refused. A conference ends for everybody when its creator leaves, unless "
            "`end_when_creator_leaves` is false. A party that sends no audio for `rtp_timeout` and is not on hold is "
            "removed. When the TAS stops, all conferences end.")]
story += [P("The phone may name a party by the number as it was dialled. The TAS translates it with the rules of section "
            "`numbering`, with the creator's area code; such a number has no `phone-context`, so "
            "`numbering.default_class` must be `home_local`. With numbering off, or with no rule that matches, the merge "
            "fails: the core answers 404.")]
story += [P("To switch it on: set `enabled: true` and `media_address`, check that `sip.listen` is one address (not "
            "0.0.0.0) that the S-CSCF reaches, and restart the TAS. What the rest of the network needs:")]
story += B([
    "P-CSCF: the call must go on after the last NOTIFY of a REFER (RFC 3515 §2.4.6). vectorcore-IMS does this from "
    "commit 124569d; with an older one the merge drops the audio.",
    "Trunk for outside parties: when an outside party is merged, the TAS calls it with the creator's number in From and "
    "the conference address in P-Asserted-Identity (TS 24.147 §5.3.2.5.4). The gateway must accept that. The INVITE "
    "carries Replaces (RFC 3891), which the gateway must follow to its existing call.",
    "Asterisk as the gateway (PJSIP): on the endpoint toward the IMS set `from_domain=<home domain>` and "
    "`user_eq_phone=yes`, and give the caller's number with its + before dialling into the IMS, for example "
    "`Set(CALLERID(num)=+${CALLERID(num)})` when it arrives as country code and number. The phone copies the caller's "
    "address into the REFER, and the TAS calls it back there.",
    "Known problem, Nokia 225 4G (firmware 19.00.17.00): when another phone merges it into a conference, it has no "
    "audio in either direction and is removed after about 30 seconds (`rtp_timeout`). It accepts the new call but keeps "
    "its audio on the old one. Seen when the Nokia was the call on hold. Two iPhones and an outside caller work.",
])
story += [H("Charging", 1)]
story += [P("The module `charging` asks an online charging system (OCS) over Ro (TS 32.299, RFC 4006) before a call goes "
            "on, asks for more time while it lasts, and hangs up both sides when the credit is used up. Section `charging`; "
            "off by default, and read at start only. The OCS holds the rates and the accounts and decides who is prepaid "
            "or postpaid: the TAS does the same for both.")]
story += [simple_table(["Call", "Who pays"], [
    ["Ordinary call", "The caller, from the answer on. Ringing is not charged, nor is part of a second at the end."],
    ["Forwarded call", "The caller for the call to the number dialled, and the forwarding user for the forwarded part: two "
                       "sessions in the OCS."],
    ["Conference", "Each call for who made it until the merge; after that the user who made the conference, for each party."],
    ["Not charged", "Emergency calls; calls forwarded to voicemail, unless `charge_voicemail` is true; users without the "
                    "charging iFC."],
], [1.3 * inch, FW - 1.3 * inch])]
story += [P("To switch it on:")]
story += B([
    "Set `charging.enabled: true`, and `charging.ocs.realm` if the OCS's realm is not `diameter.destination_realm`. "
    "`sip.listen` must be one address. The OCS is reached over the peers of the `diameter` section; a DRA routes by realm "
    "and application 4. Restart the TAS.",
    "Give the paying users the charging iFC (chapter 9). It alone decides whose calls are charged.",
    "Give each of them an account in the OCS. A user with the iFC and no account cannot call.",
])
story += [P("What to choose:")]
story += B([
    "`refusal_code`, what a caller without credit gets: 403, the code of TS 32.260, or 603. Without 2G/3G choose 603: after a "
    "403 an iPhone tries the call over 2G/3G, and leaves LTE (SOS) for about half a minute. A caller whose call was "
    "forwarded gets 480 when the forwarding user has no credit.",
    "`failure_handling`, when the OCS does not answer: `terminate` refuses new calls and ends those in progress when their "
    "time must be renewed; `continue` lets calls go on uncharged (the Charging page counts them); a value from the OCS "
    "wins.",
    "The iFC's DefaultHandling, when the TAS itself does not answer: 0 lets calls go on uncharged, 1 stops them.",
])
story += [P("When the TAS stops, it hangs up the charged calls and sends each one's last request to the OCS first.")]
story += [P("CGRateS as the OCS: `docs/cgrates` has the configuration, example rates, a script that loads them, and the known "
            "problems. The most important: `sessions.channel_sync_interval` must be `\"0\"`, or calls that last past its "
            "interval are charged twice.")]
story += [H("Announcements", 1)]
story += [P("The module `announcements` tells a caller why a call failed: the message is played before the call ends, without "
            "answering it, so the caller is not charged (early media, TS 24.628 §4.2 and Annex D). Then the caller's phone gets "
            "the same error as without the module. Off by default, and read at start only. Built and tested with simulated "
            "phones; not yet tried in the lab.")]
story += [simple_table(["Message", "Played when", "In the example"], [
    ["cannot-be-completed", "Wrong or incomplete number: 404, 484, 604, or Q.850 cause 1 or 28.", "on"],
    ["not-available", "The phone is off or without coverage and there is no voicemail: 480 or cause 20. Not when it rang.", "on"],
    ["outgoing-barred", "The caller's own outgoing barring refused the call.", "off"],
    ["no-credit", "Charging refused the call. No recording comes with the TAS: make your own.", "off"],
    ["anonymous-refused", "The called user refuses callers who hide their number: 433 or cause 24.", "off"],
], [1.6 * inch, FW - 2.6 * inch, 1.0 * inch], mono_first=True)]
story += [P("To switch it on:")]
story += B([
    "Copy the recordings from `sounds/en-us-callie/announcements` to `announcements.directory`, or use your own: WAV, PCM "
    "16 bit, mono, 16000 Hz. The TAS reads them at start and stops with an error if one is missing or of another kind. "
    "Files of messages that are off are not read.",
    "Set `media_address` and the ports, and let audio (RTP) from them reach the phones. `sip.listen` must be one address.",
    "Set `announcements.enabled: true`, restart, and give the users the announcements iFC (chapter 9), before all others.",
])
story += B([
    "The list is a table of your own: the first message that matches is played. Several files are played one after the other, "
    "so two languages are two files.",
    "Only callers of your own network hear a message; callers from outside get the error and hear their own network's.",
    "Never for emergency calls. Not when the called side has already played something, or when the caller's phone does not "
    "support reliable provisional responses (100rel).",
])
story += [H("USSD codes", 1)]
story += [P("The module `ussd` answers a code that the user dials, such as `*135#`, with a text on the phone's screen (USSD over IMS, "
            "TS 24.390). There is no audio, and nothing is charged. Off by default. `*135#` works in the lab with a Sonim; the iPhones and the Nokia tried there do not get an answer.")]
story += B([
    "Each entry of `ussd.codes` has a code, its text, and `enabled` to turn that code on or off. `{number}` in a text is the number of the user who dials.",
    "`{balance}` in a text is what is left on the user's account. The TAS asks the OCS over Ro; that charges nothing. It needs "
    "`charging.enabled: true`, and an OCS that sends the amount: `docs/cgrates` has the rule for CGRateS. Write the currency in the text "
    "yourself, and its number in `ussd.balance.currency`. Built and tested with CGRateS on a development machine; not yet tried in the lab.",
    "When the OCS does not give the balance, the phone shows `ussd.balance.unavailable`.",
    "A code that is not listed, or is off, gets the error of the standard; the phone chooses its own words for it.",
    "Changes to the codes apply when the file is saved, without a restart.",
    "It needs the USSD iFC (chapter 9), before all others, and a phone that sends USSD over IMS. A phone that does not would need 2G or 3G for it.",
    "Not built: menus that ask the user something, and texts from a system other than the OCS.",
])
story += [H("Settings from the phone (XCAP)", 1)]
story += [P("Phones read and change their own supplementary service settings over the Ut interface: XCAP (RFC 4825) "
            "on HTTP, with the simservs document of TS 24.623. The TAS is the XCAP server (section `xcap`). It serves "
            "each user's document from the HSS, so the phone, the web UI and the API see the same settings: a change "
            "on one shows on the others. The ETag is the HSS sequence number.")]
story += B([
    "The phone finds the server by its XCAP host name, for example "
    "`xcap.ims.mnc001.mcc001.pub.3gppnetwork.org`: DNS must point it at `xcap.listen`. The root path is `xcap.root`.",
    "Only phones in `xcap.allowed_sources` are served; others get 403. With `xcap.authentication: none` any of them can "
    "change any user's settings; `gba` makes each phone log in with its SIM (next section).",
    "Services over XCAP: call forwarding (communication-diversion), call waiting (communication-waiting) and "
    "Show My Caller ID (originating-identity-presentation-restriction). Others, such as barring, get 409.",
    "The phone always sees the five forwarding rules (CFU, CFB, CFNR, CFNRc, CFNL), switched off with an empty number "
    "until set (GSMA IR.92 §2.3.2 Note 3), and call waiting and caller ID. These starting values are not stored "
    "until the phone changes them.",
    "Switching a rule off on the phone keeps its number with `rule-deactivated`, so the HSS and the web UI still "
    "show the number: the rule is off, not removed.",
    "Call waiting and Show My Caller ID are stored only; the phone applies them itself (IR.92 §2.3.4: call waiting "
    "is terminal based; an iPhone with caller ID off sends an anonymous From and Privacy `id`).",
    "The voicemail defaults are added at call time and are not in the document, so the phone shows CFB and CFNR as "
    "off even when calls go to voicemail.",
    "A change the HSS has not yet told the TAS about (Sh notification) can make the phone's next save fail with 412; "
    "it reads the settings again and retries.",
    "An operator part with `authorized=\"false\"` refuses the phone's change with 409 (TS 24.623 §5.3.2.4).",
    "iPhones send element changes with the wrong Content-Type; `xcap.quirks.document_type_for_elements: true` "
    "accepts them (docs/quirks.md). With false, iPhones get 415 and cannot change anything.",
    "An iPhone whose identity has a caller ID name in the HSS puts that name in its XCAP requests; "
    "`xcap.quirks.name_in_xui: true` accepts them. With false, it gets 404 and shows no settings.",
    "Every request is logged as `xcap` with the source, method, URI, user, status and, for a refusal, `why`.",
])
story += [H("The phones' login (GBA)", 1)]
story += [P("With `xcap.authentication: gba` a phone proves itself with its SIM (TS 24.109), without a password and from any "
            "network: the TAS answers 401, the phone logs in at the bootstrapping server (BSF), and asks again with a key. The "
            "TAS gets the same key from the BSF over Diameter (Zn, TS 29.109). A phone can then only read and change the "
            "settings of its own user; another user's give 409 (TS 24.623 §6.2). An iPhone has logged in this way in the lab "
            "(2026-12-24).")]
story += [P("To switch it on:")]
story += B([
    "Run a BSF, such as vectorcore-BSF, on a host of its own. Phones find it by the DNS name "
    "`bsf.mnc001.mcc001.pub.3gppnetwork.org` (with your MNC and MCC), or `bsf.ims.mnc001.mcc001.pub.3gppnetwork.org`.",
    "On the DRA: Zn (application 16777220) to the BSF, and Zh (16777221) from the BSF to the HSS.",
    "Choose `xcap.gba.users_from`. `sh`: the HSS says whether the SIM belongs to the user; the HSS must check this, as "
    "vectorcore-hss does, and the BSF must send the private identity. `guss`: the BSF hands on the user's identities from "
    "the HSS.",
    "Set `xcap.authentication: gba` and restart the TAS.",
    "In every new network, test that another user's settings are refused, with the program `xcapcheck` "
    "(docs/xcapcheck.md). With `sh` and an HSS that does not check, every SIM could change every user's settings.",
])
story += B([
    "If the BSF does not answer, phones get 503: they are never let in without a login.",
    "`allow_qop_auth: false` keeps requests from being changed on the way: the login then covers the request's body.",
    "`gba_probe` is a lab test that locks every phone out. Leave it false.",
])
story += [H("The forwarded call", 1)]
story += B([
    "The Request-URI becomes the target as a SIP URI with `user=phone` and the cause: "
    "`sip:+15550111@ims.example.net;user=phone;cause=486` (TS 24.604 §4.5.2.6.2.2, RFC 4458).",
    "History-Info (RFC 7044) gets an entry for the forwarding user and one for the target. When a response caused the "
    "forwarding, the user's entry carries it as an escaped Reason.",
    "The caller gets 181 Call Is Being Forwarded with the forwarding user's identity in P-Asserted-Identity "
    "(TS 24.604 §4.5.2.6.4).",
    "The request goes back to the S-CSCF on its `odi` Route. The S-CSCF first runs the forwarding user's "
    "ORIGINATING_CDIV filters, if the profile has any, then routes it to the target like any call.",
    "Calls to a PSAP callback (Priority: psap-callback, RFC 7090) are never forwarded.",
])
story += [Preformatted("INVITE sip:+15550111@ims.example.net;user=phone;cause=486 SIP/2.0\n"
                       "History-Info: <sip:+15550100@ims.example.net;user=phone?Reason=SIP%3Bcause%3D486>;index=1\n"
                       "History-Info: <sip:+15550111@ims.example.net;user=phone;cause=486>;index=1.1;mp=1",
                       st["code"])]
story += [H("Limits", 1)]
story += B([
    "Diversion limit: a call already forwarded `max_diversions` times (counted from History-Info entries with a "
    "forwarding cause) is refused with 480, or 486 for busy, and `Warning: 399 <host> \"Too many diversions "
    "appeared\"` (TS 24.604 §4.5.2.6.1). The overview counts these.",
    "No-reply timer: starts at the first 180 Ringing, not when the call is offered. The user's NoReplyTimer (5 to "
    "180 s) wins over `no_reply_timer`.",
    "iPhone Live Voicemail: with it on, the iPhone answers by itself (seen after 14 s of ringing), so a longer "
    "no-reply timer never runs out and neither the user's no-answer forwarding nor the voicemail server gets the call. "
    "Turn it off on the phone (Settings, Apps, Phone, Live Voicemail) or set a shorter timer.",
    "If the phone answers just as the no-reply timer fires, the TAS acknowledges that answer and ends it with BYE "
    "(Reason SIP;cause=408): the caller is connected to the forwarding target.",
    "When the caller supports 199 (RFC 6228), the TAS ends the rung phone's early dialog with a 199 after CFNR.",
])
story += [H("Voicemail", 1)]
story += [P("The voicemail system is a server of its own at its own address, `mmtel.voicemail.uri`: the voicemail server of "
            "this repository (chapter 11) or another one, such as Asterisk. To the TAS it is a forwarding target like any other (TS 24.604 §4.5.2.6.1 calls it "
            "a non-retargeting destination). The core reaches it by the I-CSCF's `ims.psi_subdomains` and DNS. The "
            "server finds the mailbox from History-Info: Asterisk takes the entry with index 1 as the forwarding user "
            "and the `cause` of the last entry as the reason.")]
story += B([
    "Default forwarding: every user forwards to voicemail on the conditions in `mmtel.voicemail.defaults` unless "
    "their own settings have a rule for that condition, even a switched-off one. The user's own rules are always "
    "tried first. A user who switched call forwarding off (`active=\"false\"`) gets no default. Nothing is written "
    "into the users' documents: the defaults are added when a call arrives, so a change of address reaches everyone.",
    "On the Forwarding and barring page, the voicemail address and the default conditions are named above the users; "
    "“Try a call” says “operator default” when a default rule applies, also for a user with no settings.",
    "Mailbox: History-Info always names the forwarding user (Asterisk reads it). `target: number` or `uri` also "
    "puts it in the Request-URI (RFC 4458), e.g. `sip:voicemail@vm.ims.example.net;cause=486;target=+15550100`, "
    "for servers whose dial plan reads it there, such as FreeSWITCH (`sip_req_params`).",
    "`over_limit: allow` lets a call reach voicemail even past `max_diversions` (operator policy, TS 24.604 "
    "§4.5.2.6.1); `reject` treats it like any other target.",
    "Checking messages: a numbering rule maps the short code to the voicemail address: `match: '^\\*86$'`, "
    "`uri: 'sip:voicemail@vm.ims.example.net'` (the rule `voicemail` of the example). Our own voicemail server also needs "
    "the listening iFC (chapter 9), or it does not know whose phone calls.",
    "Own number: with `own_number: true` a user who calls their own number gets to their messages too. It needs the outgoing "
    "mmtel iFC and, after it, the listening iFC. Leave it false if several phones share one number and call each other by it.",
    "Message waiting (the voicemail light) is between the phone and the voicemail server: an iFC sends the "
    "phone's `message-summary` SUBSCRIBE to it (chapter 9, TS 24.606).",
])
story += [H("Not done yet", 1)]
story += B([
    "Hiding the forwarding user from the target (reveal-identity-to-target false) needs the To header changed, so a "
    "B2BUA. Until then only History-Info is made private, and the log warns.",
    "A 480 from the S-CSCF while it restores a lost phone (P-CSCF restoration) does not trigger not-reachable "
    "forwarding: TS 24.604 §4.5.2.6.6 names only 408, 500 and 503.",
    "A 503 from the phone reaches the TAS as 500 (a proxy turns 503 into 500), so the History-Info Reason says 500.",
    "The PSTN does not see who forwarded: History-Info only, no Diversion header. Converting is left to the media "
    "gateway.",
    "Communication deflection, telling the caller by a recording that the call is forwarded, and notifying the forwarding "
    "user are not built.",
])
story += [PageBreak()]

# 8 Call flows ----------------------------------------------------------
story += [H("8  Call flows", 0)]
story += [P("The ladders show the main messages; 100 Trying, PRACK, ACK and the P-CSCFs are left out, and the I-CSCF "
            "between the S-CSCF and itself is not drawn. One S-CSCF serves every user, as in a small deployment. Phone A "
            "calls; phone B is the user with the service; phone C is where B forwards to.")]

story += [ladder_h(H("8.1  Local numbering", 1), "Phone A dials 555 010 0123 without the country code",
                 ["Phone A", "S-CSCF", "TAS", "Far end"], [
                     ("Phone A", "S-CSCF", "INVITE tel:5550100123;phone-context=…", "sip"),
                     ("note", "S-CSCF", "orig iFC: RequestURI local, module=numbering"),
                     ("S-CSCF", "TAS", "INVITE (Route: TAS;module=numbering, S-CSCF;odi)", "sip"),
                     ("note", "TAS", "rule ten-digit: tel:+15550100123"),
                     ("TAS", "S-CSCF", "INVITE tel:+15550100123 (Route: S-CSCF;odi)", "sip"),
                     ("note", "S-CSCF", "next iFC, then routing (ENUM, static rules)"),
                     ("S-CSCF", "Far end", "INVITE tel:+15550100123", "sip"),
                     ("Far end", "S-CSCF", "200 OK", "sip"),
                     ("S-CSCF", "TAS", "200 OK", "sip"),
                     ("TAS", "S-CSCF", "200 OK", "sip"),
                     ("S-CSCF", "Phone A", "200 OK", "sip"),
                 ], "The TAS changes only the Request-URI (and P-Charging-Vector) and proxies the request back. Responses "
                    "come back through it; the ACK and later requests do not, because the TAS does not record-route.")]

story += [ladder_h(H("8.2  Forwarding always (CFU)", 1), "B forwards every call to C",
                 ["Phone A", "S-CSCF", "TAS", "Phone B", "Phone C"], [
                     ("Phone A", "S-CSCF", "INVITE B", "sip"),
                     ("note", "S-CSCF", "term iFC for B: module=mmtel"),
                     ("S-CSCF", "TAS", "INVITE B (sescase=term)", "sip"),
                     ("note", "TAS", "rule CFU matches"),
                     ("TAS", "S-CSCF", "181 Call Is Being Forwarded", "sip"),
                     ("S-CSCF", "Phone A", "181", "sip"),
                     ("TAS", "S-CSCF", "INVITE C;cause=302 + History-Info", "sip"),
                     ("S-CSCF", "Phone C", "INVITE", "sip"),
                     ("Phone C", "S-CSCF", "180, 200 OK", "sip"),
                     ("S-CSCF", "TAS", "180, 200 OK", "sip"),
                     ("TAS", "S-CSCF", "180, 200 OK", "sip"),
                     ("S-CSCF", "Phone A", "180, 200 OK", "sip"),
                 ], "Phone B never rings. The TAS adds History-Info to C's 180 and 200 if they come back without it "
                    "(TS 24.604 §4.5.2.7).")]

story += [ladder_h(H("8.3  Forwarding on busy (CFB)", 1), "B rejects the call",
                 ["Phone A", "S-CSCF", "TAS", "Phone B", "Phone C"], [
                     ("Phone A", "S-CSCF", "INVITE B", "sip"),
                     ("S-CSCF", "TAS", "INVITE B", "sip"),
                     ("TAS", "S-CSCF", "INVITE B (no rule at setup)", "sip"),
                     ("S-CSCF", "Phone B", "INVITE", "sip"),
                     ("Phone B", "S-CSCF", "486 Busy Here", "sip"),
                     ("S-CSCF", "TAS", "486", "sip"),
                     ("note", "TAS", "rule CFB matches"),
                     ("TAS", "S-CSCF", "181", "sip"),
                     ("S-CSCF", "Phone A", "181", "sip"),
                     ("TAS", "S-CSCF", "INVITE C;cause=486, new branch", "sip"),
                     ("S-CSCF", "Phone C", "INVITE", "sip"),
                     ("Phone C", "S-CSCF", "200 OK", "sip"),
                     ("S-CSCF", "TAS", "200 OK", "sip"),
                     ("TAS", "S-CSCF", "200 OK", "sip"),
                     ("S-CSCF", "Phone A", "200 OK", "sip"),
                 ], "The 486 is not passed to A. Forwarding when not reachable (CFNRc) looks the same, with 408, 500 or "
                    "503 (or no answer) from B before it rang, and cause=503.")]

story += [ladder_h(H("8.4  Forwarding on no answer (CFNR)", 1), "B rings and nobody answers",
                 ["Phone A", "S-CSCF", "TAS", "Phone B", "Phone C"], [
                     ("Phone A", "S-CSCF", "INVITE B", "sip"),
                     ("S-CSCF", "TAS", "INVITE B", "sip"),
                     ("TAS", "S-CSCF", "INVITE B", "sip"),
                     ("S-CSCF", "Phone B", "INVITE", "sip"),
                     ("Phone B", "S-CSCF", "180 Ringing", "sip"),
                     ("S-CSCF", "TAS", "180", "sip"),
                     ("note", "TAS", "no-reply timer starts (e.g. 20 s)"),
                     ("TAS", "S-CSCF", "180", "sip"),
                     ("S-CSCF", "Phone A", "180 (A hears ringing)", "sip"),
                     ("note", "TAS", "timer fires"),
                     ("TAS", "S-CSCF", "CANCEL (Reason: SIP;cause=408)", "sip"),
                     ("S-CSCF", "Phone B", "CANCEL", "sip"),
                     ("Phone B", "S-CSCF", "487", "sip"),
                     ("TAS", "S-CSCF", "181; 199 if A supports it", "sip"),
                     ("S-CSCF", "Phone A", "181", "sip"),
                     ("TAS", "S-CSCF", "INVITE C;cause=408, new branch", "sip"),
                     ("S-CSCF", "Phone C", "INVITE", "sip"),
                     ("Phone C", "S-CSCF", "180, 200 OK", "sip"),
                     ("S-CSCF", "Phone A", "180, 200 OK (via the TAS)", "sip"),
                 ], "The log shows `cdiv: ringing; no-reply timer started` with the seconds, then `cdiv: diverted`.")]
story += [PageBreak()]

# 9 iFCs ---------------------------------------------------------------
story += [H("9  Initial filter criteria (iFC)", 0)]
story += [P("Each module needs an iFC in the users' service profile in the HSS (TS 29.228 Annex B). Replace the "
            "address in `ServerName` with the TAS's name (one of `ims.names`) or address; keep the `module` parameter.")]
story += [KeepTogether([Paragraph("USSD codes (originating)", st["h3"]),
                        P("Every USSD request names the info package `g.3gpp.ussd` in Recv-Info; no quotes around it. DefaultHandling 1: without "
                          "the TAS the phone gets an error, and the code does not go on as a call."),
                        Preformatted("""<InitialFilterCriteria>
  <Priority>4</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
    <SPT><Group>0</Group>
      <SIPHeader><Header>Recv-Info</Header><Content>g.3gpp.ussd</Content></SIPHeader>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=ussd</ServerName>
    <DefaultHandling>1</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>""", st["code"])])]
story += [KeepTogether([Paragraph("Announcements (originating)", st["h3"]),
                        P("Every call a user makes, before all other modules (numbering has 10), so that the module sees every "
                          "failure behind it."),
                        Preformatted("""<InitialFilterCriteria>
  <Priority>5</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=announcements</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>""", st["code"])])]
story += [KeepTogether([Paragraph("Local numbering (originating)", st["h3"]),
                        P("Originating INVITEs whose Request-URI is a number in local format with a phone-context. For a "
                          "tel URI the RequestURI SPT matches the number part (TS 29.228 Annex F)."),
                        Preformatted("""<InitialFilterCriteria>
  <Priority>10</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><RequestURI>^[^+][^;]*;phone-context=</RequestURI></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=numbering</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>""", st["code"])])]
story += [KeepTogether([Paragraph("Call forwarding (terminating)", st["h3"]),
                        P("Terminating INVITEs, to registered users (group 0, SessionCase 1) and to unregistered users "
                          "(group 1, SessionCase 2, for forwarding when not logged in). Give it to every user who may "
                          "forward calls, and to every user when voicemail defaults are on. Without a "
                          "ProfilePartIndicator it belongs to both parts of the profile."),
                        Preformatted("""<InitialFilterCriteria>
  <Priority>20</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>1</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
    <SPT><Group>1</Group><SessionCase>2</SessionCase></SPT>
    <SPT><Group>1</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=mmtel</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>""", st["code"])])]
story += [KeepTogether([Paragraph("MMTel (outgoing barring)", st["h3"]),
                        P("The user's own INVITEs, for outgoing barring. After local numbering (10), so that the number "
                          "is already international. Without it outgoing barring does nothing to the user's own calls."),
                        Preformatted("""<InitialFilterCriteria>
  <Priority>12</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=mmtel</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>""", st["code"])])]
story += [KeepTogether([Paragraph("Charging", st["h3"]),
                        P("The INVITEs a user pays for: the user's own calls (group 0) and the forwarded part of calls the "
                          "user forwards (group 1). After local numbering (10) and outgoing barring (12), so that the OCS "
                          "sees the international number and a barred call is not charged. For prepaid users set "
                          "DefaultHandling 1: with 0 calls go on uncharged when the TAS is down."),
                        Preformatted("""<InitialFilterCriteria>
  <Priority>14</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
    <SPT><Group>1</Group><SessionCase>4</SessionCase></SPT>
    <SPT><Group>1</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=charging</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>""", st["code"])])]
story += [KeepTogether([Paragraph("Listening to voicemail (to the voicemail server)", st["h3"]),
                        P("Only for the voicemail server of chapter 11, at 192.0.2.40 here. A user's call to the voicemail address "
                          "goes there from the user's own S-CSCF, which adds P-Served-User: so the server knows the user's own "
                          "phone and asks for no PIN. After local numbering, which turns the short code into the address, and "
                          "after the TAS's other modules. The pattern is compared with the host of the "
                          "address only, and its port if it has one: `^192\\.0\\.2\\.40:5060$` (TS 29.228 Annex F). No two iFCs of a user may have the same priority. "
                          "With charging in use: 22 is after the charging iFC (14), so listening is charged; 13 makes it free."),
                        Preformatted("""<InitialFilterCriteria>
  <Priority>22</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
    <SPT><Group>0</Group><RequestURI>^vm\\.ims\\.example\\.net$</RequestURI></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.40:5060</ServerName>
    <DefaultHandling>1</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>""", st["code"])])]
story += [KeepTogether([Paragraph("Message waiting (to the voicemail server)", st["h3"]),
                        P("The phone's SUBSCRIBE to its own message-summary goes to the voicemail server, not the TAS "
                          "(TS 24.606 Annex B). 192.0.2.40 stands for the voicemail server. DefaultHandling is still to "
                          "be decided: 0 would send an unanswered SUBSCRIBE on towards the phone itself."),
                        Preformatted("""<InitialFilterCriteria>
  <Priority>30</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>SUBSCRIBE</Method></SPT>
    <SPT><Group>0</Group>
      <SIPHeader><Header>Event</Header><Content>^message-summary</Content></SIPHeader>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.40:5060</ServerName>
    <DefaultHandling>1</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>""", st["code"])])]
story += [H("Notes", 1)]
story += B([
    "SessionCase 0 is ORIGINATING_REGISTERED, 1 TERMINATING_REGISTERED, 2 TERMINATING_UNREGISTERED, 4 "
    "ORIGINATING_CDIV (TS 29.228 Annex B). The S-CSCF runs SessionCase 2 and 4 filters since vectorcore-IMS 5b3975d.",
    "No mmtel iFC with SessionCase 4 is needed: that case is the forwarding user's originating services (barring, "
    "charging) on the forwarded call, sent with P-Served-User `;orig-cdiv`; the mmtel module passes it on unchanged.",
    "DefaultHandling 0 (SESSION_CONTINUED): if the TAS does not answer, or the module is off, the call goes on without "
    "the service. That suits these modules: a call is better than no call. For prepaid users see Charging above.",
    "With ConditionTypeCNF 0 the SPTs of one group are ANDed and the groups ORed. To translate MESSAGE (SMS over IP) "
    "too, repeat the numbering SPTs as group 1 with Method MESSAGE.",
    "Priority: a smaller value is checked first. USSD comes first of all, then announcements. Put local numbering before every other originating service, so that "
    "they see an international number, and after any iFC for codes that change a service.",
    "The S-CSCF must send P-Served-User with the session case (vectorcore-IMS `isc.served_user_params: true`) and "
    "must list the TAS where it expects application servers. `ims.trusted` on the TAS must list the S-CSCF.",
])
story += [PageBreak()]

# 10 Troubleshooting ---------------------------------------------------
story += [H("10  Troubleshooting", 0)]
story += [P("The Logs page, filtered by Call-ID or “cdiv”, is the first place to look. With `log.level: debug` and "
            "`sip.trace: true` every message is logged whole (they hold phone numbers: switch it off afterwards).")]
story += [simple_table(["Log record or symptom", "Meaning", "What to check"], [
    ["request refused, code 403, module request from an untrusted source", "A module request came from an address not "
     "in `ims.trusted`.", "`ims.trusted` holds every S-CSCF address."],
    ["request refused, code 503, module … is off or unknown", "The module is off, or the `module` parameter in the iFC is "
     "misspelt. The S-CSCF applies DefaultHandling.", "`numbering.enabled` and `mmtel.enabled`; the "
     "ServerName in the iFC."],
    ["next hop not found", "The TAS could not resolve the S-CSCF's host in Route; the caller gets 500.",
     "`ims.dns_server` resolves the S-CSCF's name."],
    ["local numbering: not an originating request; passed on", "P-Served-User has no `sescase=orig`.",
     "`isc.served_user_params` on the S-CSCF; the iFC's SessionCase."],
    ["local numbering: passed on unchanged", "The number was not home-local or no rule matched (`why`, `class`).",
     "`home_domains`, `prefixes` and the rules on the Settings page."],
    ["cdiv: diverted", "A call was forwarded: user, rule, cause and new Request-URI; `operator_default=true` for a "
     "voicemail default.", "—"],
    ["cdiv: diversion limit reached; allowed to voicemail", "Past `max_diversions`, forwarded to voicemail "
     "(`over_limit: allow`).", "—"],
    ["cdiv: ringing; no-reply timer started", "The served phone rang; CFNR will fire after the seconds given.", "—"],
    ["cdiv: diversion limit reached", "The call was already forwarded `max_diversions` times; refused.",
     "A forwarding loop between users (B to C, C to B)."],
    ["cdiv: target not usable; not diverted", "The target is not a tel or SIP URI the TAS can use.",
     "The user's target; “Try a call” shows the same note."],
    ["cdiv: settings not readable", "The user's document does not parse; only the voicemail defaults apply.",
     "Open the user on the Forwarding and barring page: the XML tab shows the error."],
    ["conference: party left, soon after joining", "`why` gives the reason; with no audio for `rtp_timeout` the party is "
     "removed.", "The Conferences page: packets from the party. The firewall between the media relay and "
     "`media_address`; the Nokia problem in the Conference calls section."],
    ["Merging fails, no conference record", "The phone's call to the conference address did not reach the TAS, or "
     "conferences are off.", "`mmtel.conference.enabled`; the user's originating mmtel iFC."],
    ["charging: call refused, why=no credit left", "The OCS gave no time (4012). The caller got `refusal_code`; 480 when the "
     "payer is a forwarding user.", "The payer's (`served`) account in the OCS."],
    ["charging: call refused, why=refused by the OCS", "The record before it, `ro service stopped`, has the result: 5030 no "
     "account, 5031 no rate for the number, anything else a fault.", "The account and the rates in the OCS."],
    ["charging: call refused, why=no answer from the OCS", "Nothing answered in `answer_timeout`, or the DRA could not deliver "
     "(3002).", "The OCS; the DRA's route for the realm and application 4; the Diameter peer on the overview page."],
    ["ro service goes on without credit control", "The call goes on uncharged: `failure_handling` is `continue` and no OCS "
     "answered, or the OCS wants no control (4011).", "The OCS, if it did not answer."],
    ["ro final request not accepted, result=5012", "The OCS had closed the session before the call ended; it may have charged "
     "the call twice.", "CGRateS: `sessions.channel_sync_interval` must be `\"0\"` (docs/cgrates)."],
    ["Calls are not charged, no charging record", "The request never reached the charging module.",
     "The user has the charging iFC; `isc.served_user_params` on the S-CSCF; `charging.enabled`."],
    ["An iPhone shows SOS after a refused call", "It tried the call over 2G/3G after a 403.", "`charging.refusal_code: 603`."],
    ["xcap … status=403 why=\"source address not in xcap.allowed_sources\"", "A phone outside the allowed ranges.",
     "`xcap.allowed_sources` holds the phones' address ranges (the IMS APN)."],
    ["xcap … status=404", "Not a user's simservs document: wrong AUID, document name or XUI, or an empty rule id.",
     "`xcap.root`; the phone's XCAP root URI. With why=\"the XUI is not a SIP or tel URI\" and a name in `user`: "
     "`xcap.quirks.name_in_xui: true`, then airplane mode on and off on the phone. The phone also gets 404 on a GET of a node that is not there."],
    ["xcap … status=409", "Refused by the settings rules: a service the TAS does not offer over XCAP, a service not "
     "authorized for the user, or a change TS 24.623 §6.2 forbids. `why` names it.", "The operator part in the HSS."],
    ["xcap … status=415", "Element PUT with the document's Content-Type (iPhones).",
     "`xcap.quirks.document_type_for_elements: true`."],
    ["xcap … status=503", "The HSS did not answer.", "The Diameter peer (overview page), the DRA, the HSS."],
    ["xcap … status=401 why=\"login needed\"", "Normal: the first answer to a phone that has not logged in yet "
     "(`xcap.authentication: gba`).", "Only when nothing follows: DNS for the BSF's name, the BSF's own log."],
    ["xcap … status=401 why=\"the BSF does not know this login, or it is over\"", "The key has run out; the phone gets a new "
     "one by itself.", "If it never ends: whether the DRA sends Zn to the BSF the phones use."],
    ["xcap … status=503 with GBA on", "The BSF, or the HSS, did not answer.", "`why`; the DRA's route for application 16777220 "
     "(Zn); the BSF."],
    ["announcement: playing, then ended", "A message was played; `message` names it.", "—"],
    ["announcement: not played", "`why`: the called side played something itself, the caller's phone does not support 100rel, "
     "no free media port.", "For ports: `announcements.port_min` and `port_max`."],
    ["Calls fail without a message, no announcement record", "No message fits the error, or the request never reached the module.",
     "`codes` and `causes` of the messages; the announcements iFC; `announcements.enabled`."],
    ["ussd: answered", "The text went to the phone; `ussd` is the code.", "—"],
    ["ussd: not answered as asked", "`why`: the code is not in `ussd.codes` or is off; its text needs the user's number and the identity has none; or the OCS did "
     "not give the balance.", "`ussd.codes`; for a balance the Charging page, the user's account, and docs/cgrates."],
    ["ussd: request refused", "`why` says what is wrong with the phone's request.", "—"],
    ["A USSD code fails, no ussd record", "The request never reached the module.", "The USSD iFC, without quotes in `Content`; `ussd.enabled`; "
     "whether the phone sends USSD over IMS at all."],
    ["Phone cannot reach its settings, no xcap record", "Its requests do not reach the TAS.",
     "DNS for the XCAP host name; `xcap.enabled` and `xcap.listen`; a firewall on port 80."],
    ["Calls are not forwarded, no cdiv record", "The request never reached the mmtel module.",
     "The user has the mmtel iFC; P-Served-User carries `sescase=term`; “Try a call” for the user."],
], [2.0 * inch, 2.4 * inch, FW - 4.4 * inch])]
story += [PageBreak()]

# 11 Voicemail server ---------------------------------------------------
vrows = parse_yaml(ex_file("voicemail"), "voicemail")
vrs = restart_set("voicemail")
story += [H("11  The voicemail server", 0)]
story += [P("The voicemail server is a program of its own, `bin/voicemail`, usually on its own host. The TAS forwards calls to it as "
            "to any voicemail system (chapter 7). In the lab (2026-12-25) it took a message, sent the message waiting SMS, and played "
            "the messages to a user who called their own number. Visual voicemail has not been tried there yet.")]
story += [H("What it does", 1)]
story += B([
    "Takes messages: answers a forwarded call, plays the greeting, and records after the tone. `#`, hanging up, silence or the "
    "longest length ends the message; `#` during the greeting skips it.",
    "Lets users listen: a call to the voicemail address from the user's own phone opens their mailbox. "
    "It says how many new and saved messages there are.",
    "Shows waiting messages on the phone (MWI, TS 24.606), and by SMS for phones that do not subscribe.",
    "Shows the messages in a list on the phone (visual voicemail, GSMA TS.46), when switched on.",
    "From other phones, with number and PIN, when `access.other_phones` is on.",
])
story += [simple_table(["Key", "Main menu", "During a message", "Greeting and PIN menu"], [
    ["1", "Hear the new messages", "Hear it again", "Hear your greeting"],
    ["2", "Hear the saved messages", "Save it and go on", "Record a new greeting"],
    ["3", "", "Delete it", "Go back to the standard greeting"],
    ["4", "", "", "Set your PIN"],
    ["*", "", "The message before", "Main menu"],
    ["0", "Greeting and PIN menu", "Greeting and PIN menu", ""],
], [0.6 * inch, (FW - 0.6 * inch) / 3, (FW - 0.6 * inch) / 3, (FW - 0.6 * inch) / 3], mono_first=True)]
story += [P("After the last message comes the main menu again.")]
story += [ladder("B does not answer; the caller A leaves a message", ["Phone A", "S-CSCF", "TAS", "Voicemail", "Phone B"], [
    ("Phone A", "S-CSCF", "INVITE B", "sip"),
    ("S-CSCF", "TAS", "INVITE B (module=mmtel)", "sip"),
    ("note", "TAS", "B busy, not answering or not reachable: forward"),
    ("TAS", "S-CSCF", "INVITE voicemail", "sip"),
    ("S-CSCF", "Voicemail", "INVITE voicemail (History-Info: B)", "sip"),
    ("Voicemail", "S-CSCF", "200 OK", "sip"),
    ("S-CSCF", "TAS", "200 OK", "sip"),
    ("TAS", "S-CSCF", "200 OK", "sip"),
    ("S-CSCF", "Phone A", "200 OK", "sip"),
    ("Voicemail", "Phone A", "greeting and tone; then A speaks", "media"),
    ("Voicemail", "Phone B", "NOTIFY: 1 new", "sip"),
], "The call to phone B itself, the I-CSCF and the P-CSCFs are left out. The mailbox comes from History-Info, or from `target=` "
   "when `mmtel.voicemail.target` is on. The NOTIFY goes to B's phone when it has subscribed, through the P-CSCF.")]
story += [H("Setting it up", 1)]
story += B([
    "Build: `make build` makes `bin/voicemail`. Copy `config/voicemail.example.yaml` and start it with "
    "`bin/voicemail -c /etc/vectorcore/voicemail.yaml`; `-d` also logs to the console.",
    "Recordings: copy `sounds/en-us-callie/voicemail` to the directory in `voicemail.prompts` (see Recordings below). Without "
    "all of them the server does not start.",
    "TAS: set `mmtel.voicemail.uri` to the address in `voicemail.addresses`, and the default forwarding (chapter 7).",
    "Core: the address must lead to the server: a subdomain in DNS and in the I-CSCF's `ims.psi_subdomains`. List the S-CSCFs and "
    "I-CSCFs in `ims.trusted`, and the S-CSCFs alone in `ims.s_cscf`, with the SIP port (`192.0.2.20:6060`) when an I-CSCF has the "
    "same address.",
    "iFCs: one for listening and one for message waiting (chapter 9). The S-CSCF must send P-Served-User with its parameters "
    "(`isc.served_user_params: true`).",
    "HSS: the DRA routes Sh (application 16777217) by realm. The HSS must allow the server's realm to read public identities "
    "(Data-Reference 10).",
])
story += [P("Mailboxes need no account: with `voicemail.mailboxes: everybody` each subscriber in the HSS gets one when it is first "
            "needed; with `made` only those you add on the Mailboxes page. With `hss.enabled: false` only `made` works. They are "
            "files in `voicemail.directory`: back that up.")]
story += [H("Who may listen without a PIN", 1)]
story += [P("Only the user's own phone. It is known by P-Served-User with `sescase=orig` and `regstate=reg`, which the user's S-CSCF adds "
            "(RFC 5502), and it counts only from the servers in `ims.s_cscf`. The caller's number alone is not enough: on a call from another network that network sets it, and a false one "
            "would open anybody's mailbox. `access.trust_asserted_identity: true` turns this protection off. "
            "`access.pin_on_own_phone: true` asks for the PIN on the own phone too.")]
story += [H("Message waiting by SMS", 1)]
story += B([
    "Switch it on with `message_waiting.sms.enabled`. The server sends an SMS without text that shows or removes the phone's "
    "voicemail sign (TS 23.040 §9.2.3.24.2, TS 23.038 §4), over SMPP 3.4.",
    "It needs an SMPP account on the SMSC (section `smsc`). The password is in a file of its own, `smsc.password_file`, because the "
    "Settings page shows the configuration.",
    "`when: not_subscribed` leaves out users whose phone has subscribed over SIP; `delay` makes one SMS of several changes.",
])
story += [H("Visual voicemail", 1)]
story += [P("The phone lists the messages, plays and deletes them. The user turns it on in the phone, which sends an SMS to the server, "
            "gets a login back by SMS, and reads the messages over IMAP. Off by default (`visual_voicemail.enabled`). Parts of TS.46 "
            "are not built: leaving messages over SMTP, greetings from the phone, messages as text.")]
story += B([
    "On the server: `server` is a DNS name phones can ask on their data connection. Do not change it later: phones would have to turn "
    "visual voicemail off and on. Without `imap.certificate` and `key` the messages go over the network unencrypted; the certificate "
    "must be for that name and signed by someone phones trust.",
    "On the SMSC: the SMPP account must be allowed to bind as transceiver, and SMS to `sms_number` must be routed to it.",
    "On Android phones, these carrier settings, which come from a carrier app or the phone's maker, not from the network:",
])
story += [simple_table(["Carrier setting", "Value"], [
    ["vvm_type_string", "`vvm_type_omtp`"],
    ["vvm_destination_number_string", "`visual_voicemail.sms_number`"],
    ["vvm_port_number_int", "`visual_voicemail.sms_port`"],
    ["vvm_cellular_data_required_bool", "`true` if the server cannot be reached over Wi-Fi"],
], [2.6 * inch, FW - 2.6 * inch], mono_first=True)]
story += B([
    "iPhones: Apple publishes nothing on this; do not count on it.",
    "A lost phone: “Turn off visual voicemail” on the mailbox's page makes its password worthless. Whoever has the SIM can turn it on "
    "again, so block the SIM too.",
])
story += [H("Recordings", 1)]
story += [P("English recordings come with the programs, in `sounds/`: all that the voicemail server needs, and those for the announcements "
            "of chapter 7 except `no-credit`. The standard greeting says: “The person you are trying to reach is not available. Record your "
            "message at the tone.” Other words and languages work as long as the keys stay the same: the names and proposed texts are in "
            "docs/voicemail.md. The format is WAV, PCM 16 bit, mono, 16000 Hz.")]
story += [P("Credit: the recordings are made from the English “Callie” sounds of the FreeSWITCH project (freeswitch.org), Copyright 2008-2012 "
            "Michael Collins, licensed under the Creative Commons Attribution 3.0 Unported License (CC BY 3.0). They were changed: cut, "
            "joined, and two made louder. Keep `sounds/README.md` and the licence file with them when you pass them on.")]
story += [H("Web pages and API", 1)]
story += [P("At `api.listen` (127.0.0.1:8086 in the example), with a browser: Overview (counters, connections to the HSS and the SMSC), "
            "Mailboxes (find, add and delete them; delete messages; remove a PIN; go back to the standard greeting), Settings and Logs. "
            "There is no login yet: whoever reaches the address sees who called whom, and can delete mailboxes. Keep it on a management "
            "network. Messages can be played there only with `api_listening: true`.")]
story += [simple_table(["Path", "Method", "What"], [
    ["/api/v1/mailboxes", "GET, POST", "Every mailbox; makes one for a user"],
    ["/api/v1/mailboxes/{id}", "GET, DELETE", "A mailbox with the list of its messages; deletes it for good"],
    ["/api/v1/mailboxes/{id}/greeting", "DELETE", "Back to the standard greeting"],
    ["/api/v1/mailboxes/{id}/pin", "DELETE", "Removes the PIN; the user sets a new one from their own phone"],
    ["/api/v1/mailboxes/{id}/visual", "DELETE", "Turns visual voicemail off and makes the phone's password worthless"],
    ["/api/v1/mailboxes/{id}/messages/{message}", "DELETE", "Deletes a message for good"],
    ["/api/v1/mailboxes/{id}/messages/{message}/audio", "GET", "The message as WAV; only with `api_listening: true`"],
    ["/api/v1/health, status, logs, settings", "GET (settings also PUT)", "As on the TAS"],
    ["/metrics", "GET", "Prometheus metrics, `voicemail_*`: mailboxes, messages, calls, refused requests, wrong PINs, SMS, IMAP, "
                        "`voicemail_smsc_connected`, `voicemail_diameter_open`"],
], [2.75 * inch, 1.0 * inch, FW - 3.75 * inch], mono_first=True)]
story += [H("Privacy", 1)]
story += B([
    "Messages are files that only the program's user can read. They are not encrypted.",
    "`messages.keep_days` deletes messages, heard or not. How long they may be kept is a matter of your law.",
    "When a subscriber leaves, delete their mailbox.",
])
story += [H("Voicemail settings", 1)]
story += [P("The sections `log`, `shutdown_timeout`, `sip`, `transactions` and `api` are those of chapter 3. Everything but `log.level` and "
            "`sip.trace` takes effect only after a restart.")]
story += [settings_table([x for x in vrows if x["path"].split(".")[0] not in COMMON], vrs)]
story += [H("Voicemail troubleshooting", 1)]
story += [simple_table(["Log record or symptom", "Meaning", "What to check"], [
    ["The server does not start: recordings", "A file is missing or of another format; the error names it.",
     "`voicemail.prompts`; the files of `sounds/en-us-callie/voicemail`."],
    ["voicemail: request refused, code 403, not from the core", "The call came from an address not in `ims.trusted`.",
     "`ims.trusted` holds every S-CSCF and I-CSCF."],
    ["voicemail: request refused, code 403, not the user's own phone", "A call to listen, without P-Served-User of a registered user.",
     "The listening iFC; `isc.served_user_params` on the S-CSCF; `ims.s_cscf` holds this S-CSCF, with the right port. For other phones: `access.other_phones`."],
    ["voicemail: request refused, code 404, not a voicemail address", "The Request-URI is not in the list.", "`voicemail.addresses`."],
    ["voicemail: request refused, code 404, forwarded, but neither target nor History-Info names the mailbox",
     "The forwarded call does not say whose it was.", "History-Info on the way from the TAS; `mmtel.voicemail.target: number`."],
    ["voicemail: request refused, no mailbox for …", "The HSS does not know the user, or could not be asked, or `mailboxes` is `made`.",
     "The Diameter peer on the overview; the HSS's permission for public identities."],
    ["voicemail: wrong PIN", "`blocked=true`: `access.block_after` was reached.", "Remove the PIN on the mailbox's page if the "
     "user forgot it."],
    ["voicemail: no media port", "More calls than ports.", "`media.port_min` and `port_max`; `calls.max`."],
    ["No voicemail sign on the phone", "The phone has not subscribed: no record “phone subscribed to message waiting”.",
     "The message waiting iFC; else message waiting by SMS."],
    ["no connection to the SMSC", "SMPP is not up; it is tried again.", "`smsc.address`, `system_id`, the password file; the SMSC's log."],
], [2.0 * inch, 2.4 * inch, FW - 4.4 * inch])]
story += [PageBreak()]

# Appendix -------------------------------------------------------------
story += [H("Appendix: example config files", 0)]
story += [P("The example files as shipped in `config/`. Copy them, replace every address and name, and adjust the timers "
            "and the numbering rules.")]
for n, role in enumerate(["tas", "voicemail"]):
    if n:
        story += [PageBreak()]
    story += [H(f"config/{role}.example.yaml", 1)]
    lines = ex_file(role).read_text().splitlines()
    for k in range(0, len(lines), 40):
        story += [Preformatted("\n".join(lines[k:k + 40]), st["code"] if k == 0 else st["codecont"],
                               maxLineLength=118, newLineChars="  ")]

doc = Doc(str(OUT))
doc.multiBuild(story)
print("wrote", OUT)
