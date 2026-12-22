// Tests of the barring form's XML handling (src/barring.ts), with jsdom as in
// simservs.test.ts. Run: npm test
import assert from "node:assert/strict";
import { test } from "node:test";
import { JSDOM } from "jsdom";

const w = new JSDOM("").window;
Object.assign(globalThis, { DOMParser: w.DOMParser, XMLSerializer: w.XMLSerializer, Node: w.Node });
const { editBarring, programmes, readBarring } = await import("../src/barring.ts");
const { edit, readForm } = await import("../src/simservs.ts");

test("every programme can be switched on, off and on again", () => {
  for (const p of programmes) {
    let x = editBarring("", { op: "programme", id: p.id, on: true });
    let f = readBarring(x);
    assert.deepEqual(f[p.dir].rules, { [p.id]: { id: p.id, on: true } }, x);
    assert.match(x, /<allow>false<\/allow>/);
    assert.ok(!x.includes("communication-diversion"), "no forwarding element added");
    x = editBarring(x, { op: "programme", id: p.id, on: false });
    f = readBarring(x);
    assert.deepEqual(f[p.dir].rules, { [p.id]: { id: p.id, on: false } });
    x = editBarring(x, { op: "programme", id: p.id, on: true });
    assert.ok(!x.includes("rule-deactivated"));
    assert.equal(x.match(/<cp:rule /g)?.length, 1);
  }
});

test("switching off what is not there adds no rule", () => {
  assert.ok(!editBarring("", { op: "programme", id: "BAOC", on: false }).includes("<cp:rule "));
});

test("the two directions are separate, and active is kept per direction", () => {
  let x = editBarring("", { op: "programme", id: "BAIC", on: true });
  x = editBarring(x, { op: "programme", id: "BOIC", on: true });
  x = editBarring(x, { op: "active", dir: "outgoing", on: false });
  const f = readBarring(x);
  assert.equal(f.incoming.active, true);
  assert.equal(f.outgoing.active, false);
  assert.deepEqual(Object.keys(f.incoming.rules), ["BAIC"]);
  assert.deepEqual(Object.keys(f.outgoing.rules), ["BOIC"]);
});

test("forwarding and barring in one document leave each other alone", () => {
  let x = edit("", { op: "rule", kind: "CFU", target: "tel:+15550111", on: true });
  x = editBarring(x, { op: "programme", id: "ACR", on: true });
  x = edit(x, { op: "timer", value: "30" });
  assert.equal(readForm(x).rules.CFU?.target, "tel:+15550111");
  assert.equal(readBarring(x).incoming.rules.ACR?.on, true);
});

test("rules by condition, whatever their id; other rules are listed and kept", () => {
  const x = `<ss:simservs xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<ss:outgoing-communication-barring><cp:ruleset>
<cp:rule id="r1"><cp:conditions><ss:roaming/><ss:international/></cp:conditions><cp:actions><ss:allow>false</ss:allow></cp:actions></cp:rule>
<cp:rule id="BAOC"><cp:conditions><cp:identity><cp:one id="tel:+15550177"/></cp:identity></cp:conditions><cp:actions><ss:allow>false</ss:allow></cp:actions></cp:rule>
<cp:rule id="ok"><cp:conditions/><cp:actions><ss:allow>true</ss:allow></cp:actions></cp:rule>
</cp:ruleset></ss:outgoing-communication-barring></ss:simservs>`;
  const f = readBarring(x).outgoing;
  assert.deepEqual(f.rules, { "BOIC-Roam": { id: "r1", on: true } });
  assert.deepEqual(f.others, [
    { id: "BAOC", what: "condition identity" },
    { id: "ok", what: "allows calls" },
  ]);
  const y = editBarring(x, { op: "programme", id: "BAOC", on: true });
  assert.match(y, /<cp:rule id="BAOC-2">/); // the id was taken
  assert.match(y, /<ss:allow>false/);
  assert.equal(readBarring(y).outgoing.others.length, 2);
});
