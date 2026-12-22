// The barring part of the simservs document (TS 24.611 §4.9): reading the
// incoming and outgoing barring rules into a form, and changing the document
// in place, as src/simservs.ts does for call forwarding.
// No React here: web/test/barring.test.ts runs it under Node.
import { CP, kid, kids, load, make, NS, pretty, xsBool } from "./simservs.ts";

export type Dir = "incoming" | "outgoing";
const elementOf = (d: Dir) => `${d}-communication-barring`;

// The barring programmes: those of GSMA IR.92 §2.3.1 table 2.1, and anonymous
// communication rejection (TS 24.611 §4.5.2.6.1). Each is a rule with
// allow=false, told by its conditions; the id is only for a new rule.
export type Programme = { id: string; dir: Dir; conds: string[]; label: string; help: string };
export const programmes: Programme[] = [
  { id: "BAIC", dir: "incoming", conds: [], label: "All incoming calls", help: "Every call to the user gets 603." },
  {
    id: "ACR",
    dir: "incoming",
    conds: ["anonymous"],
    label: "Anonymous callers",
    help: "Calls whose caller withholds the number get 433.",
  },
  {
    id: "BIC-Roam",
    dir: "incoming",
    conds: ["roaming"],
    label: "All incoming calls when roaming",
    help: "Bars nothing yet: the TAS does not know when a user is roaming.",
  },
  {
    id: "BAOC",
    dir: "outgoing",
    conds: [],
    label: "All outgoing calls",
    help: "Every call the user makes gets 603, except emergency calls.",
  },
  {
    id: "BOIC",
    dir: "outgoing",
    conds: ["international"],
    label: "International calls",
    help: "Numbers outside the home country code (Settings: mmtel.barring.home_country_code).",
  },
  {
    id: "BOIC-exHC",
    dir: "outgoing",
    conds: ["international-exHC"],
    label: "International calls except to the home country",
    help: "The same as International calls until roaming is known: the user is taken to be at home.",
  },
  {
    id: "BOIC-Roam",
    dir: "outgoing",
    conds: ["international", "roaming"],
    label: "International calls when roaming",
    help: "Bars nothing yet: the TAS does not know when a user is roaming.",
  },
];

export type DirForm = {
  present: boolean;
  active: boolean;
  rules: Record<string, { id: string; on: boolean }>; // by programme id
  others: { id: string; what: string }[];
};
export type BarringForm = Record<Dir, DirForm>;

function elementIn(doc: Document, d: Dir): Element | undefined {
  const root = doc.documentElement;
  return root.namespaceURI === NS && root.localName === elementOf(d) ? root : kid(root, NS, elementOf(d));
}

// programmeOf is the programme a rule stands for, or why it is none.
function programmeOf(rule: Element, d: Dir): { p?: Programme; on: boolean; why: string } {
  let on = true;
  const conds: string[] = [];
  const cs = kid(rule, CP, "conditions");
  for (const c of cs ? [...cs.children] : []) {
    if (c.namespaceURI === NS && c.localName === "rule-deactivated") on = false;
    else if (c.namespaceURI === NS) conds.push(c.localName);
    else return { on, why: `condition ${c.localName}` };
  }
  // RFC 4745 §10.2: a rule without <allow> counts as allow=false.
  if (xsBool(kid(kid(rule, CP, "actions"), NS, "allow")?.textContent ?? null, false)) return { on, why: "allows calls" };
  const p = programmes.find((x) => x.dir === d && x.conds.length === conds.length && x.conds.every((c) => conds.includes(c)));
  return { p, on, why: `conditions ${conds.join(", ")}` };
}

function readDir(doc: Document, d: Dir): DirForm {
  const e = elementIn(doc, d);
  const f: DirForm = { present: !!e, active: true, rules: {}, others: [] };
  if (!e) return f;
  f.active = xsBool(e.getAttribute("active"), true);
  const rs = kid(e, CP, "ruleset");
  for (const r of rs ? kids(rs, CP, "rule") : []) {
    const id = r.getAttribute("id") ?? "";
    const { p, on, why } = programmeOf(r, d);
    if (p && !f.rules[p.id]) f.rules[p.id] = { id, on };
    else f.others.push({ id, what: p ? `a second rule for "${p.label}"` : why });
  }
  return f;
}

export function readBarring(xml: string): BarringForm {
  const doc = load(xml.trim() ? xml : none);
  return { incoming: readDir(doc, "incoming"), outgoing: readDir(doc, "outgoing") };
}

const none = `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="${NS}" xmlns:cp="${CP}"/>`;

export type BarringEdit = { op: "active"; dir: Dir; on: boolean } | { op: "programme"; id: string; on: boolean };

// editBarring changes one switch. The barring element is never removed: the
// TAS keeps a stored service that a saved document leaves out.
export function editBarring(xml: string, e: BarringEdit): string {
  const doc = load(xml.trim() ? xml : none);
  const p = e.op === "programme" ? programmes.find((x) => x.id === e.id)! : undefined;
  const dir = e.op === "active" ? e.dir : p!.dir;
  let el = elementIn(doc, dir);
  if (!el) {
    if (doc.documentElement.localName !== "simservs") throw new Error("the document is not a simservs document");
    el = make(doc, NS, elementOf(dir));
    el.setAttribute("active", "true");
    doc.documentElement.appendChild(el);
  }
  if (e.op === "active") {
    el.setAttribute("active", e.on ? "true" : "false");
    return pretty(doc);
  }
  let rs = kid(el, CP, "ruleset");
  if (!rs) {
    rs = make(doc, CP, "ruleset");
    el.appendChild(rs);
  }
  const rules = kids(rs, CP, "rule");
  const r = rules.find((x) => programmeOf(x, dir).p === p);
  if (r) {
    // As for call forwarding: off keeps the rule, with rule-deactivated.
    let conds = kid(r, CP, "conditions");
    if (!conds) {
      conds = make(doc, CP, "conditions");
      r.insertBefore(conds, r.firstElementChild);
    }
    const dea = kid(conds, NS, "rule-deactivated");
    if (e.on) dea?.remove();
    else if (!dea) conds.appendChild(make(doc, NS, "rule-deactivated"));
  } else if (e.on) {
    const ids = new Set(rules.map((x) => x.getAttribute("id")));
    let id = p!.id;
    for (let i = 2; ids.has(id); i++) id = `${p!.id}-${i}`;
    const n = make(doc, CP, "rule");
    n.setAttribute("id", id);
    const conds = make(doc, CP, "conditions");
    for (const c of p!.conds) conds.appendChild(make(doc, NS, c));
    const acts = make(doc, CP, "actions");
    const allow = make(doc, NS, "allow");
    allow.textContent = "false";
    acts.appendChild(allow);
    n.append(conds, acts);
    rs.appendChild(n);
  }
  return pretty(doc);
}
