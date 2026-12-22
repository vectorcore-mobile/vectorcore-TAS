// The simservs document (TS 24.623 §6.2) as the Call forwarding page edits it:
// reading the communication diversion rules (TS 24.604 §4.9) into a form, and
// changing the document in place, so that what the form does not show is kept.
// Barring (src/barring.ts) edits the same document.
// No React here: web/test/simservs.test.ts runs it under Node.

export const NS = "http://uri.etsi.org/ngn/params/xml/simservs/xcap"; // TS 24.623 §6.2
export const CP = "urn:ietf:params:xml:ns:common-policy"; // RFC 4745
const XMLNS = "http://www.w3.org/2000/xmlns/";

// The forwarding kinds of GSMA IR.92 §2.3.8 table 2.2, each a rule with one
// condition (TS 24.604 §4.9.1.3). The ids are the ones phones use.
export type Kind = "CFU" | "CFB" | "CFNR" | "CFNRc" | "CFNL";
export const kinds: { kind: Kind; cond: string | null; label: string; help: string }[] = [
  { kind: "CFU", cond: null, label: "Always", help: "Every call, as soon as it arrives." },
  { kind: "CFB", cond: "busy", label: "When busy", help: "The phone is busy or the user rejects the call (486)." },
  { kind: "CFNR", cond: "no-answer", label: "No answer", help: "The phone rings for the no-reply time and nobody answers." },
  {
    kind: "CFNRc",
    cond: "not-reachable",
    label: "Not reachable",
    help: "The phone does not answer at all, or 408/500/503 before it rings.",
  },
  {
    kind: "CFNL",
    cond: "not-registered",
    label: "Not logged in",
    help: "The user is not registered (needs the mmtel iFC with SessionCase 2). Not-reachable never applies then.",
  },
];
const kindOfCond: Record<string, Kind> = { busy: "CFB", "no-answer": "CFNR", "not-reachable": "CFNRc", "not-registered": "CFNL" };

export const empty = `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="${NS}" xmlns:cp="${CP}">
  <communication-diversion active="true">
    <cp:ruleset/>
  </communication-diversion>
</simservs>`;

export type RuleView = { id: string; target: string; on: boolean };
export type Other = { id: string; what: string };
export type Form = {
  hasCD: boolean;
  active: boolean;
  timer: string;
  rules: Partial<Record<Kind, RuleView>>;
  others: Other[];
};

export const kids = (e: Element, ns: string, local?: string) =>
  [...e.children].filter((c) => c.namespaceURI === ns && (local === undefined || c.localName === local));
export const kid = (e: Element | null | undefined, ns: string, local: string) => (e ? kids(e, ns, local)[0] : undefined);

export function load(xml: string): Document {
  const doc = new DOMParser().parseFromString(xml, "application/xml");
  const err = doc.getElementsByTagName("parsererror")[0];
  if (err) throw new Error(err.textContent?.split("\n")[0] ?? "not XML");
  return doc;
}

function cdOf(doc: Document): Element | undefined {
  const root = doc.documentElement;
  if (root.namespaceURI === NS && root.localName === "communication-diversion") return root;
  return kid(root, NS, "communication-diversion");
}

// xs:boolean (TS 24.623 §6.2: active defaults to true).
export const xsBool = (v: string | null, dflt: boolean) => (v === null ? dflt : v.trim() === "true" || v.trim() === "1");

// kindOf is the form kind of a rule, or why the form cannot show it.
function kindOf(rule: Element): { kind?: Kind; on: boolean; target: string; why?: string } {
  const conds = kid(rule, CP, "conditions");
  let kind: Kind = "CFU";
  let on = true;
  let n = 0;
  for (const c of conds ? [...conds.children] : []) {
    if (c.namespaceURI === NS && c.localName === "rule-deactivated") on = false;
    else if (c.namespaceURI === NS && kindOfCond[c.localName]) {
      kind = kindOfCond[c.localName]!;
      n++;
    } else return { on, target: "", why: `condition ${c.localName}` };
  }
  if (n > 1) return { on, target: "", why: "several conditions" };
  const fw = kid(kid(rule, CP, "actions"), NS, "forward-to");
  if (!fw) return { on, target: "", why: "no forward-to" };
  return { kind, on, target: kid(fw, NS, "target")?.textContent?.trim() ?? "" };
}

export function readForm(xml: string): Form {
  const doc = load(xml);
  const cd = cdOf(doc);
  const f: Form = { hasCD: !!cd, active: true, timer: "", rules: {}, others: [] };
  if (!cd) return f;
  f.active = xsBool(cd.getAttribute("active"), true);
  f.timer = kid(cd, NS, "NoReplyTimer")?.textContent?.trim() ?? "";
  for (const r of kids(kid(cd, CP, "ruleset") ?? cd, CP, "rule")) {
    const id = r.getAttribute("id") ?? "";
    const k = kindOf(r);
    if (k.kind && !f.rules[k.kind]) f.rules[k.kind] = { id, target: k.target, on: k.on };
    else f.others.push({ id, what: k.why ?? `a second ${k.kind} rule` });
  }
  return f;
}

// make adds an element in ns, with the prefix the document already uses.
export function make(doc: Document, ns: string, local: string): Element {
  const root = doc.documentElement;
  let p = "";
  if (!root.isDefaultNamespace(ns)) {
    p = root.lookupPrefix(ns) ?? "";
    if (!p) {
      p = ns === NS ? "ss" : "cp";
      root.setAttributeNS(XMLNS, `xmlns:${p}`, ns);
    }
  }
  return doc.createElementNS(ns, p ? `${p}:${local}` : local);
}

// pretty indents the document again: the schema has no mixed content.
export function pretty(doc: Document): string {
  const walk = (e: Element, depth: number) => {
    for (const n of [...e.childNodes]) if (n.nodeType === Node.TEXT_NODE && !n.textContent?.trim()) e.removeChild(n);
    const elems = [...e.children];
    if (elems.length === 0) return;
    for (const c of elems) {
      e.insertBefore(doc.createTextNode("\n" + "  ".repeat(depth + 1)), c);
      walk(c, depth + 1);
    }
    e.appendChild(doc.createTextNode("\n" + "  ".repeat(depth)));
  };
  walk(doc.documentElement, 0);
  return `<?xml version="1.0" encoding="UTF-8"?>\n` + new XMLSerializer().serializeToString(doc.documentElement);
}

export type Edit =
  | { op: "active"; on: boolean }
  | { op: "timer"; value: string }
  | { op: "rule"; kind: Kind; target?: string; on?: boolean }
  | { op: "remove"; kind: Kind };

export function edit(xml: string, e: Edit): string {
  const doc = load(xml.trim() ? xml : empty);
  let cd = cdOf(doc);
  if (!cd) {
    cd = make(doc, NS, "communication-diversion");
    cd.setAttribute("active", "true");
    doc.documentElement.appendChild(cd);
  }
  let rs = kid(cd, CP, "ruleset");
  if (!rs) {
    rs = make(doc, CP, "ruleset");
    cd.appendChild(rs);
  }
  const find = (kind: Kind) => kids(rs!, CP, "rule").find((r) => kindOf(r).kind === kind);
  switch (e.op) {
    case "active":
      cd.setAttribute("active", e.on ? "true" : "false");
      break;
    case "timer": {
      let t = kid(cd, NS, "NoReplyTimer");
      if (e.value === "") t?.remove();
      else {
        if (!t) {
          t = make(doc, NS, "NoReplyTimer");
          cd.insertBefore(t, cd.firstElementChild); // first in the sequence (TS 24.604 §4.9.2)
        }
        t.textContent = e.value;
      }
      break;
    }
    case "remove":
      find(e.kind)?.remove();
      break;
    case "rule": {
      let r = find(e.kind);
      if (!r) {
        const ids = new Set(kids(rs, CP, "rule").map((x) => x.getAttribute("id")));
        let id: string = e.kind;
        for (let i = 2; ids.has(id); i++) id = `${e.kind}-${i}`;
        r = make(doc, CP, "rule");
        r.setAttribute("id", id);
        const conds = make(doc, CP, "conditions");
        const c = kinds.find((k) => k.kind === e.kind)!.cond;
        if (c) conds.appendChild(make(doc, NS, c));
        const acts = make(doc, CP, "actions");
        const fw = make(doc, NS, "forward-to");
        fw.appendChild(make(doc, NS, "target"));
        acts.appendChild(fw);
        r.append(conds, acts);
        rs.appendChild(r);
      }
      if (e.target !== undefined) {
        const fw = kid(kid(r, CP, "actions"), NS, "forward-to")!;
        let t = kid(fw, NS, "target");
        if (!t) {
          t = make(doc, NS, "target");
          fw.insertBefore(t, fw.firstElementChild);
        }
        t.textContent = e.target;
      }
      if (e.on !== undefined) {
        let conds = kid(r, CP, "conditions");
        if (!conds) {
          conds = make(doc, CP, "conditions");
          r.insertBefore(conds, r.firstElementChild);
        }
        const dea = kid(conds, NS, "rule-deactivated");
        if (e.on) dea?.remove();
        else if (!dea) conds.appendChild(make(doc, NS, "rule-deactivated"));
      }
      break;
    }
  }
  return pretty(doc);
}

// A number typed as +<digits> becomes a tel URI (RFC 3966); a URI is kept.
export function asTarget(v: string): string {
  const t = v.trim();
  if (/^\+[\d\s\-().]+$/.test(t)) return "tel:+" + t.replace(/\D/g, "");
  return t;
}
export const isURI = (t: string) => /^(tel|sips?):\S+$/i.test(t);

// problems lists what keeps the form from being saved.
export function problems(f: Form): string[] {
  const p: string[] = [];
  if (f.timer !== "") {
    const n = Number(f.timer);
    if (!Number.isInteger(n) || n < 5 || n > 180) p.push("The no-reply time must be a whole number of seconds from 5 to 180.");
  }
  for (const k of kinds) {
    const r = f.rules[k.kind];
    if (r && r.on && !isURI(r.target))
      p.push(`${k.label}: enter the number as +<country code><number>, or a tel: or sip: URI.`);
  }
  return p;
}

// The user a typed identity names: a number as +<digits> is a tel URI.
export function asUser(v: string): string | null {
  const t = asTarget(v);
  return isURI(t) ? t : null;
}

