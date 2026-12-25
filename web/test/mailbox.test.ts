// Tests of what the voicemail server's pages say (voicemail/src/mailbox.ts). Run: npm test
import assert from "node:assert/strict";
import { test } from "node:test";
import { caller, identity, length, matching, title, type Mailbox, type Message } from "../voicemail/src/mailbox.ts";

const box = (home: string, ...identities: string[]): Mailbox => ({
  id: "id" + home,
  home,
  identities,
  created: "2026-12-25T00:00:00Z",
  new_messages: 0,
  old_messages: 0,
  own_greeting: false,
  pin_set: false,
});

test("a mailbox is named by its number", () => {
  assert.equal(title(box("sip:alice@example.net", "sip:alice@example.net", "tel:+15550100001")), "+15550100001");
  assert.equal(title(box("sip:alice@example.net", "sip:alice@example.net")), "alice");
});

test("the filter finds numbers however they are typed", () => {
  const l = [box("tel:+15550100001", "tel:+15550100001"), box("sip:bob-1@example.net", "sip:bob-1@example.net")];
  assert.deepEqual(matching(l, "(555) 010-0001"), [l[0]]);
  assert.deepEqual(matching(l, "Bob-1"), [l[1]]);
  assert.deepEqual(matching(l, " "), l);
  assert.deepEqual(matching(l, "carol"), []);
});

test("what is typed for a new mailbox becomes a URI", () => {
  assert.equal(identity(" +1 (555) 010-0001 "), "tel:+15550100001");
  assert.equal(identity("alice@example.net"), "sip:alice@example.net");
  assert.equal(identity("tel:+15550100001"), "tel:+15550100001");
  // A number without + could be in any country.
  for (const v of ["5550100001", "", "+", "alice", "sip:", "a b@c"]) assert.equal(identity(v), "", v);
});

test("caller and length", () => {
  const m = { from: "", withheld: true } as Message;
  assert.equal(caller(m), "withheld");
  assert.equal(caller({ ...m, withheld: false }), "not known");
  assert.equal(caller({ ...m, withheld: false, from: "tel:+15550100009" }), "+15550100009");
  assert.equal(length(59.6), "1:00");
  assert.equal(length(5), "0:05");
});
