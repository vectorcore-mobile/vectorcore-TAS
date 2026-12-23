// Tests of what the Conferences page says (src/conference.ts). Run: npm test
import assert from "node:assert/strict";
import { test } from "node:test";
import { codecText, silent, who, type Party } from "../src/conference.ts";

test("the number is shown out of the URI", () => {
  assert.equal(who("sip:+15550100001@ims.example.net;user=phone"), "+15550100001");
  assert.equal(who("tel:+15550100002;phone-context=x"), "+15550100002");
  assert.equal(who("sip:al%20ice@example.net"), "al ice");
  assert.equal(who("sip:%zz@example.net"), "%zz");
});

test("a connected party is silent when its count stands still", () => {
  const p = (status: Party["status"], received: number): Party => ({
    uri: "tel:+15550100001",
    creator: false,
    status,
    audio: { received, sent: 0, refused: 0, late: 0, lost: 0, jitter_ms: 0 },
  });
  assert.equal(silent(p("connected", 0), undefined), false);
  assert.equal(silent(p("connected", 0), 0), true);
  assert.equal(silent(p("connected", 200), 100), false);
  assert.equal(silent(p("on-hold", 100), 100), false);
});

test("codecs", () => {
  assert.equal(codecText("G722"), "G.722 (HD)");
  assert.equal(codecText(undefined), "");
});
