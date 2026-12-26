// What the Mailboxes pages say, apart from the drawing.
// No React here: web/test/mailbox.test.ts runs it under Node.
import { who } from "../../src/conference.ts";
import type { components } from "./api.gen";

export type Mailbox = components["schemas"]["Mailbox"];
export type Message = components["schemas"]["MailboxMessage"];

// The number to show for a mailbox: a tel URI if it has one, else what it was made with.
export const title = (b: Mailbox) => who(b.identities.find((i) => i.startsWith("tel:")) ?? b.home);

// The mailboxes with every word of the filter in one of their identities. A
// number may be typed with spaces, dashes or brackets.
export function matching(list: Mailbox[], filter: string): Mailbox[] {
  const f = filter.trim().toLowerCase();
  const plain = /^[+\d\s().-]+$/.test(f) ? f.replace(/[\s().-]/g, "") : f;
  return plain ? list.filter((b) => [b.id, b.home, ...b.identities].some((i) => i.toLowerCase().includes(plain))) : list;
}

// What was typed for a new mailbox, as a URI: a number with + is a tel URI.
export function identity(v: string): string {
  const t = v.trim();
  if (/^(sips?|tel):./i.test(t)) return t;
  if (/^\+[\d\s().-]*\d[\d\s().-]*$/.test(t)) return "tel:" + t.replace(/[\s().-]/g, "");
  if (/^[^@\s]+@[^@\s]+$/.test(t)) return "sip:" + t;
  return "";
}

// Why the call was forwarded: the cause values as TS 24.604 §4.5.2.6.2.2 uses them.
const reasons: Record<string, string> = {
  "302": "all calls forwarded",
  "404": "phone not registered",
  "408": "no answer",
  "480": "call deflected",
  "486": "busy",
  "487": "call deflected while ringing",
  "503": "not reachable",
};
export const reasonText = (r: string) => reasons[r] ?? r;

export const caller = (m: Message) => (m.withheld ? "withheld" : m.from ? who(m.from) : "not known");

export function length(seconds: number): string {
  const s = Math.round(seconds);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}
