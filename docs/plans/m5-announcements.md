# Plan — M5: announcements

2026-12-24. **Steps 1 to 4 built 2026-12-24, not yet in the lab.** The operator is away from the lab and asked for
work that needs no answers, so the proposals of §6 were taken; each is a setting, or can still be changed.

A call that fails today ends with a tone, or nothing. The TAS shall tell the caller why: "Your call cannot
be completed as dialed", "The person you are calling is not available".

Versions as pinned in `docs/specs.md`: TS 24.628 V17.0.0, TS 24.229 V17.19.0, GSMA IR.92 17.0.

## 1. What the specs ask

| Part | What it says | Source |
|---|---|---|
| Is it required? | No: "A service may provide an announcement". What triggers one is outside the spec | TS 24.628 §4.2.1 NOTE, §4.2.4 |
| A failed call, four ways | an Error-Info header (a link); early media as "gateway" (Annex G); early media in an early dialog of its own (Annex D); or answer the call and play | TS 24.628 §4.2.4 |
| Early media | A provisional response with P-Early-Media `sendonly` or `sendrecv`. No other dialog of the call may say either meanwhile | Annex D, G; RFC 5009 §8 |
| Own early dialog | Its To tag differs from the one between the phones; ended with a=inactive, or a 199 if the caller supports it | Annex D |
| Afterwards | The error response, with a Reason header with the proper cause | §4.2.4, Annex G |
| The phone | Must support P-Early-Media and early media | IR.92 §2.2.7 |

## 2. What we have

- **Media:** `internal/mixer` sends and receives RTP in G.722 and G.711. It cannot play files. The P-CSCF
  converts for the phones, as for conferences.
- **Two call paths in the TAS:** MMTel calls pass a proxy (`internal/proxy`); charged calls a B2BUA
  (`internal/b2bua`). An announcement must work in both. The proxy's `Recover` already sees each failure
  before the caller does; the B2BUA has `failure`.
- **The core lets it through** (read in vectorcore-IMS, 2026-12-24): the P-CSCF removes P-Early-Media only from
  what the *called* phone sends (`roles/pcscf/pcscf.go`, `noEarlyMedia`), not from what goes to the caller.
  Two early dialogs of one call passed its local test (its HANDOFF, 2026-12-04). Not yet tried with a real phone.
- **Who fails how:** a phone that is off or not registered gives 480 (S-CSCF `routing.go`). The MGCF passes the
  phone network's cause in Reason (TS 29.163, `firstAnswerToIMS`). An invalid number goes to the core's default
  route, today our switch, which plays its own announcement (`docs/plans/m0-m1.md`).

## 3. Proposed design

- **How:** early media in an early dialog of its own (Annex D), then the original error with Reason. It works the same whether
  the called side has already sent a provisional response or not; the gateway way does not. Never by
  answering the call: the caller could be charged.
- **Steps of one announcement:** the call fails → reliable 183 with our SDP and P-Early-Media `sendonly` → PRACK
  → if the caller still has to reserve its bearer (preconditions), wait for its UPDATE → play → the original error.
  If the caller hangs up: stop at once, 487.
- **No announcement, just the error as today**, when:
  - it is an emergency call, or a callback from an emergency centre;
  - the caller does not support reliable responses (100rel), or offers no codec of ours;
  - the other side already sent early media of its own (P-Early-Media `sendonly` or `sendrecv`): it has played its own;
  - it rang first, for messages marked so in the table: a refused call is not "not available";
  - no free port, or anything else fails here: an announcement never makes a call worse.
- **Which message when:** a table in the config, first match wins. By SIP code, and by the Q.850 cause in Reason
  if there is one (more exact: a wrong number is cause 1). Each entry has its own on/off, files, number of
  repeats. One longest time for all.
- **Whose calls:** the caller's side (originating iFC) plays, because it sees every failure, wherever it
  happens. So one TAS plays, not two. Callers from outside get our error code, and their own network plays its message.
- **Where in the code:** `internal/mixer` gets a file player; the 183/PRACK/UPDATE part is a piece of its
  own that both call paths use; `roles/tas/announce` holds the table and the decision. State lives on the
  call, one clean-up path. M6 (voicemail) reuses the player for greetings.
- **Files:** WAV, 16 bit, mono, 16 kHz, read with the standard library and checked at start. Several files in
  one entry are played in order, which also does two languages.
- **Charging:** the call was never answered, so nothing is charged; the Ro session ends when the call fails, not after the message.
- **Off by default.** Counters, a list of the messages with on/off in the web UI, and a manual chapter.

Example (names not final; the values are examples, not defaults):

```yaml
announcements:
  enabled: false
  max_time: 30s
  messages:
    - {name: bad-number,    codes: [404, 484, 604], causes: [1, 28], files: [bad-number.wav], repeats: 2, enabled: true}
    - {name: not-available, codes: [480], causes: [20], only_if_not_rung: true, files: [not-available.wav], repeats: 2, enabled: true}
```

## 4. Steps

1. **File player** in `internal/mixer`, tested against known audio.
2. **Early dialog** (183, PRACK, UPDATE, cancel) with tests against the captured iPhone INVITE.
3. **Proxy and B2BUA** each hold a failed call until the message has ended.
4. **`roles/tas/announce`**, config, counters: "cannot be completed" and "not available". **First lab test**: iPhone, Nokia,
   Sonim; free and charged calls; hanging up during the message.
5. **Barring and forwarding:** outgoing barring and refused anonymous callers (TS 24.611), "your call is being
   forwarded" (TS 24.604). These play on the called user's side or before the call goes on, so step 3 needs more.
6. **Credit:** no credit left, and the warning before it runs out (M4, TS 32.281). The warning plays during a call and needs the media to pass
   through us: the hardest one, its own plan.
7. Web UI, manual.

Call waiting and hold messages (TS 24.615, 24.610) come after that, if wanted.

**As built (steps 1 to 4), where it differs from §3:**

- A module of its own with its own iFC, first in the caller's chain (`docs/ifc.md`), instead of a part of MMTel
  and of charging. It sees the failures of barring, charging and forwarding too, and the B2BUA needs no change.
- `internal/proxy` got `Decision.Defer`: it holds a failure back until the role lets it go.
- `internal/mixer`: `Room.Play`, `ParseWAV`; the SDP code of the conference moved there (`Description`).
  `internal/sdp/qos.go`: preconditions.
- `roles/tas/announce`: the table, the early dialog, the playing. `roles/tas/announcements.go`: whose calls.
- No 199: the error follows at once and ends the early dialog too.
- The caller has not reserved its bearer within `setup_time`: with optional preconditions the message is played all
  the same, with mandatory ones not (RFC 3312 §5.1).
- The section is read at start only.

**Step 5, first half, and step 6, first half (built 2026-12-24):**

- Outgoing barring and "no credit" have the code of a user who declines (603; credit: 403 or 603). The module that
  refuses the call notes why in a Warning header field (code 399, RFC 3261 §20.43), the announcements module takes it
  out and plays the message with that `when`. The phone never sees the note. It is written only while announcements
  are on. A caller whose call was forwarded is not told of the forwarding user's credit (TS 32.260 §5.3.2.3.2).
- A refused anonymous caller (433) needs no code: a line in the table. Incoming barring (603) neither: `codes: [603]`
  with `only_if_not_rung`. A phone that declines without ringing looks the same, so its text must fit both.

**Not built: "your call is being forwarded".** It plays before the call goes on, not after a failure: the TAS of the
user who forwards must hold the call, play to the caller (any caller, from outside too), then send the call on and give
the caller's phone a second early dialog. That depends on how phones take the first early dialog, so it waits for
the lab test of step 4. The 181 (TS 24.604 §4.5.2.6.4) tells the caller's phone already.

**For the lab:** (a) the P-CSCF and the phone with a reliable 183 whose Contact is the TAS; (b) whether the iPhone
sends the UPDATE that `a=conf` asks for: if not, each message starts after `setup_time`, and the log says "played
without"; (c) what our switch sends for an invalid number; (d) hanging up during a message.

## 5. Risks

- **Phones:** IR.92 requires early media, but how each phone behaves with an early dialog after a failed one must be seen
  in the lab. Step 4 shows this early.
- **Both sides playing:** a switch that plays a message without P-Early-Media cannot be told from an ordinary
  183. The caller would hear both, one after the other. `OPEN:` what our switch sends; a capture of a call to
  an invalid number answers it.
- **A message holds the call open** for its length. `max_time` must stay below the core's limit for an unanswered call
  (Timer C, RFC 3261 §16.6: more than 3 minutes).

## 6. Questions for the operator

Open; built as proposed. Changing 1 to 5 needs the configuration only (2: the iFC decides whose calls come).

1. **"Cannot be completed as dialed": who plays it?** The TAS or the switch? Proposal: the TAS, so all messages have
   one voice; the core's default route must then answer with an error (404) instead of playing. The TAS stays quiet if the switch plays anyway and says so.
2. **Only for our own callers?** Proposal: yes, as in §3.
3. **Recordings:** the operator's own, or do we ship a default set? Proposal: the TAS takes any WAV file; the operator
   supplies them. **Decided 2026-12-25 (operator):** we ship those of the FreeSWITCH project, with credit (`sounds/`). None of them says
   that the credit is used up.
4. **Languages:** one, or two in a row (English, then Spanish)? The TAS does not know a caller's language.
5. **Repeats and longest time:** 2 times and 30 s?
6. **The first two messages** (step 4) as listed, and the order of steps 5 and 6?
