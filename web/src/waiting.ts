// The communication waiting part of the simservs document (TS 24.615 §4.8.3:
// an element with only the active attribute), read and changed in place as
// src/simservs.ts does for call forwarding.
// No React here: web/test/waiting.test.ts runs it under Node.
import { CP, kid, load, make, NS, pretty, xsBool } from "./simservs.ts";

const none = `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="${NS}" xmlns:cp="${CP}"/>`;

const elementIn = (doc: Document) => kid(doc.documentElement, NS, "communication-waiting");

// An absent element is on, as the TAS shows it to phones over XCAP
// (roles/tas/simservs/ut.go startingServices).
export function readWaiting(xml: string): { present: boolean; active: boolean } {
  const e = elementIn(load(xml.trim() ? xml : none));
  return { present: !!e, active: xsBool(e?.getAttribute("active") ?? null, true) };
}

export function editWaiting(xml: string, on: boolean): string {
  const doc = load(xml.trim() ? xml : none);
  let e = elementIn(doc);
  if (!e) {
    if (doc.documentElement.localName !== "simservs") throw new Error("the document is not a simservs document");
    e = make(doc, NS, "communication-waiting");
    doc.documentElement.appendChild(e);
  }
  e.setAttribute("active", on ? "true" : "false");
  return pretty(doc);
}
