// Tests of what the Charging page says (src/charging.ts). Run: npm test
import assert from "node:assert/strict";
import { test } from "node:test";
import { allowed, clock, ocsState, talked, type Call, type Charging } from "../src/charging.ts";

const status = (x: Partial<Charging>): Charging => ({
  enabled: true, active: 0, calls: 0, refused: 0, stopped: 0, uncharged: 0, ocs_failures: 0, ...x,
});
const call = (x: Partial<Call>): Call => ({
  id: "a", payer: "sip:+15550100001@example.net", forwarding: false, to: "tel:+15550100002", started: "2026-12-23T10:00:00Z",
  controlled: true, granted_seconds: 60, final: false, session: "s", call_id: "c", ...x,
});

test("the OCS is known by its last answer", () => {
  const early = "2026-12-23T10:00:00.5Z", late = "2026-12-23T10:00:01Z";
  assert.equal(ocsState(status({ enabled: false })).text, "off");
  assert.equal(ocsState(status({})).text, "not asked yet");
  assert.equal(ocsState(status({ last_answer: early })).tone, "ok");
  assert.equal(ocsState(status({ last_failure: early })).tone, "bad");
  assert.equal(ocsState(status({ last_answer: early, last_failure: late })).tone, "bad");
  assert.equal(ocsState(status({ last_answer: late, last_failure: early })).tone, "ok");
});

test("times", () => {
  assert.equal(clock(75.9), "1:15");
  assert.equal(clock(3661), "1:01:01");
  assert.equal(clock(-1), "0:00");
  assert.equal(talked(call({ answered: "2026-12-23T10:00:00Z" }), Date.parse("2026-12-23T10:00:30Z")), 30);
  assert.equal(talked(call({}), Date.now()), 0);
});

test("the time allowed", () => {
  assert.equal(allowed(call({})), "1:00");
  assert.equal(allowed(call({ final: true, granted_seconds: 120 })), "2:00, then the credit is used up");
  assert.equal(allowed(call({ controlled: false, granted_seconds: 0 })), "no limit from the OCS");
});
