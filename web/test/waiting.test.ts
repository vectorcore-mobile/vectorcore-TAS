// Tests of the call waiting switch (src/waiting.ts), with jsdom as in
// simservs.test.ts. Run: npm test
import assert from "node:assert/strict";
import { test } from "node:test";
import { JSDOM } from "jsdom";

const w = new JSDOM("").window;
Object.assign(globalThis, { DOMParser: w.DOMParser, XMLSerializer: w.XMLSerializer, Node: w.Node });
const { editWaiting, readWaiting } = await import("../src/waiting.ts");
const { edit, readForm } = await import("../src/simservs.ts");
const { editBarring, readBarring } = await import("../src/barring.ts");

test("absent is on; the switch adds one element and changes it", () => {
  assert.deepEqual(readWaiting(""), { present: false, active: true });
  let x = editWaiting("", false);
  assert.deepEqual(readWaiting(x), { present: true, active: false });
  assert.ok(!x.includes("communication-diversion"), "no forwarding element added");
  x = editWaiting(x, true);
  assert.deepEqual(readWaiting(x), { present: true, active: true });
  assert.equal(x.match(/communication-waiting/g)!.length, 1);
});

test("a phone's prefixed element is changed in place, the rest kept", () => {
  let x = `<ss:simservs xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap"><ss:communication-waiting active="false"/></ss:simservs>`;
  assert.deepEqual(readWaiting(x), { present: true, active: false });
  x = edit(x, { op: "rule", kind: "CFB", target: "tel:+15550111", on: true });
  x = editBarring(x, { op: "programme", id: "ACR", on: true });
  x = editWaiting(x, true);
  assert.match(x, /<ss:communication-waiting active="true"\/>/);
  assert.equal(readForm(x).rules.CFB!.target, "tel:+15550111");
  assert.equal(readBarring(x).incoming.rules.ACR!.on, true);
});

test("a document that is not simservs is not changed", () => {
  assert.throws(() => editWaiting(`<x/>`, true));
});
