// What the Charging page and the overview say, apart from the drawing.
import type { components } from "./api.gen";

export type Charging = components["schemas"]["ChargingStatus"];
export type Call = components["schemas"]["ChargedCall"];

export type OCSState = { tone: "ok" | "bad" | "idle"; text: string };

// The OCS is only known by its answers: behind a Diameter agent (DRA) the TAS
// sees the agent's connection, not the OCS's.
export function ocsState(c: Charging): OCSState {
  if (!c.enabled) return { tone: "idle", text: "off" };
  if (c.last_failure && (!c.last_answer || Date.parse(c.last_failure) > Date.parse(c.last_answer))) return { tone: "bad", text: "not answering" };
  if (!c.last_answer) return { tone: "idle", text: "not asked yet" };
  return { tone: "ok", text: "answering" };
}

// 75 -> "1:15", 3661 -> "1:01:01".
export function clock(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  const two = (n: number) => String(n).padStart(2, "0");
  const h = Math.floor(s / 3600);
  return h > 0 ? `${h}:${two(Math.floor(s / 60) % 60)}:${two(s % 60)}` : `${Math.floor(s / 60)}:${two(s % 60)}`;
}

export const talked = (c: Call, now: number) => (c.answered ? (now - Date.parse(c.answered)) / 1000 : 0);

// The time allowed: what the OCS granted so far, or why there is none.
export function allowed(c: Call): string {
  if (!c.controlled) return "no limit from the OCS";
  return c.final ? `${clock(c.granted_seconds)}, then the credit is used up` : clock(c.granted_seconds);
}
