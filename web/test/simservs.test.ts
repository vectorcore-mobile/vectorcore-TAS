// Tests of the Call forwarding page's XML handling (src/simservs.ts), with
// jsdom standing in for the browser's DOMParser and XMLSerializer.
// Run: npm test
import assert from "node:assert/strict";
import { test } from "node:test";
import { JSDOM } from "jsdom";

const w = new JSDOM("").window;
Object.assign(globalThis, { DOMParser: w.DOMParser, XMLSerializer: w.XMLSerializer, Node: w.Node });
const { asTarget, asUser, edit, empty, problems, readForm } = await import("../src/simservs.ts");

// The node an iPhone PUTs to switch on CFU, with the number replaced
// (as roles/tas/simservs/cdiv_test.go iphoneCFU).
const iphoneCFU = `<ss:communication-diversion xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap" active="true">
  <cp:ruleset xmlns:cp="urn:ietf:params:xml:ns:common-policy">
    <cp:rule id="CFU">
      <cp:conditions/>
      <cp:actions>
        <ss:forward-to>
          <ss:target>tel:5550100;phone-context=ims.example.net</ss:target>
        </ss:forward-to>
      </cp:actions>
    </cp:rule>
  </cp:ruleset>
</ss:communication-diversion>`;

test("reads the iPhone's CFU node", () => {
  const f = readForm(iphoneCFU);
  assert.equal(f.active, true);
  assert.deepEqual(f.rules.CFU, { id: "CFU", target: "tel:5550100;phone-context=ims.example.net", on: true });
  assert.deepEqual(f.others, []);
});

test("builds a document from nothing", () => {
  let x = edit("", { op: "rule", kind: "CFB", target: "tel:+15550111" });
  x = edit(x, { op: "rule", kind: "CFB", on: true });
  x = edit(x, { op: "timer", value: "25" });
  const f = readForm(x);
  assert.deepEqual(f.rules.CFB, { id: "CFB", target: "tel:+15550111", on: true });
  assert.equal(f.timer, "25");
  // No prefixes where the document's defaults serve, NoReplyTimer first.
  assert.match(x, /<communication-diversion active="true">\n {4}<NoReplyTimer>25<\/NoReplyTimer>\n {4}<cp:ruleset>/);
  assert.match(x, /<cp:conditions>\n\s*<busy\/>\n\s*<\/cp:conditions>/);
  assert.ok(!x.includes("xmlns:ss"), x);
});

test("switching off adds rule-deactivated and keeps the target", () => {
  const x = edit(iphoneCFU, { op: "rule", kind: "CFU", on: false });
  assert.match(x, /<ss:rule-deactivated\/>/);
  assert.deepEqual(readForm(x).rules.CFU, { id: "CFU", target: "tel:5550100;phone-context=ims.example.net", on: false });
  const back = edit(x, { op: "rule", kind: "CFU", on: true });
  assert.ok(!back.includes("rule-deactivated"));
});

test("a new rule in a prefixed document uses its prefixes", () => {
  const x = edit(iphoneCFU, { op: "rule", kind: "CFNR", target: "tel:+15550122" });
  assert.match(x, /<cp:rule id="CFNR">/);
  assert.match(x, /<ss:no-answer\/>/);
  assert.match(x, /<ss:target>tel:\+15550122<\/ss:target>/);
  assert.equal(readForm(x).rules.CFNR?.target, "tel:+15550122");
});

test("keeps what the form does not show", () => {
  const doc = `<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
  <communication-waiting active="true"/>
  <communication-diversion active="true">
    <cp:ruleset>
      <cp:rule id="CFB-video"><cp:conditions><busy/><media>video</media></cp:conditions>
        <cp:actions><forward-to><target>sip:video@ims.example.net</target></forward-to></cp:actions></cp:rule>
      <cp:rule id="CFB"><cp:conditions><busy/></cp:conditions>
        <cp:actions><forward-to><target>tel:+15550101</target><notify-caller>false</notify-caller></forward-to></cp:actions></cp:rule>
    </cp:ruleset>
  </communication-diversion>
</simservs>`;
  const f = readForm(doc);
  assert.deepEqual(f.others, [{ id: "CFB-video", what: "condition media" }]);
  const x = edit(doc, { op: "rule", kind: "CFB", target: "tel:+15550199" });
  assert.match(x, /<communication-waiting active="true"\/>/);
  assert.match(x, /<media>video<\/media>/);
  assert.match(x, /<target>tel:\+15550199<\/target>\s*<notify-caller>false<\/notify-caller>/);
  // CFB-video stays first: the order decides (TS 24.604 §4.9.1.1).
  assert.ok(x.indexOf('id="CFB-video"') < x.indexOf('id="CFB"'));
});

test("remove, active and timer", () => {
  let x = edit(empty, { op: "rule", kind: "CFU", target: "tel:+15550100" });
  x = edit(x, { op: "active", on: false });
  assert.equal(readForm(x).active, false);
  x = edit(x, { op: "timer", value: "30" });
  x = edit(x, { op: "timer", value: "" });
  assert.ok(!x.includes("NoReplyTimer"));
  x = edit(x, { op: "remove", kind: "CFU" });
  assert.equal(readForm(x).rules.CFU, undefined);
});

test("a new rule never reuses an id", () => {
  const doc = `<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
  <communication-diversion><cp:ruleset><cp:rule id="CFB"><cp:conditions><media>video</media></cp:conditions>
  <cp:actions><forward-to><target>tel:+1</target></forward-to></cp:actions></cp:rule></cp:ruleset></communication-diversion></simservs>`;
  const x = edit(doc, { op: "rule", kind: "CFB", target: "tel:+15550111" });
  assert.match(x, /id="CFB-2"/);
});

test("bad XML is reported", () => {
  assert.throws(() => readForm("<simservs"));
});

test("problems", () => {
  const f = readForm(edit(empty, { op: "rule", kind: "CFB", on: true }));
  assert.equal(problems(f).length, 1); // on without a target
  f.rules.CFB!.target = "tel:+15550111";
  f.timer = "4";
  assert.equal(problems(f).length, 1);
  f.timer = "180";
  assert.deepEqual(problems(f), []);
});

test("typed numbers", () => {
  assert.equal(asTarget(" +1 (555) 010-0111 "), "tel:+15550100111");
  assert.equal(asTarget("sip:alice@ims.example.net"), "sip:alice@ims.example.net");
  assert.equal(asUser("5550100"), null); // no guessing of a country code
  assert.equal(asUser("+15550100"), "tel:+15550100");
});
