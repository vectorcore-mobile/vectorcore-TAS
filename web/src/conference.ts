// What the Conferences page says about a party, apart from the drawing.
import type { components } from "./api.gen";

export type Party = components["schemas"]["ConferenceParty"];

// The user part of a SIP or tel URI: the number, for most.
export function who(uri: string): string {
  const v = uri.replace(/^(sips?|tel):/i, "").split(/[@;?]/)[0] ?? "";
  try {
    return decodeURIComponent(v) || uri;
  } catch {
    return v || uri;
  }
}

export const statusText: Record<Party["status"], string> = {
  "dialing-in": "calling in",
  "dialing-out": "being called",
  connected: "connected",
  "on-hold": "on hold",
};

// G.722 is wideband ("HD"); the names are those of RFC 3551.
export function codecText(c?: string): string {
  return c === "G722" ? "G.722 (HD)" : c === "PCMA" ? "G.711 A-law" : c === "PCMU" ? "G.711 µ-law" : (c ?? "");
}

// A connected party whose count of received packets stayed the same between two
// readings is not heard now: it is quiet (phones may stop sending in silence),
// or its audio does not get here. before is undefined at the first reading.
export const silent = (p: Party, before: number | undefined) => p.status === "connected" && before !== undefined && p.audio.received <= before;
