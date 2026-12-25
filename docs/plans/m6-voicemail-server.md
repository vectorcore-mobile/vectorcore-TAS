# Plan — M6: voicemail server

2026-12-24. **Steps 1 to 5 and 7, and the API and web pages of step 6, are built** (operator, 2026-12-24: "You can start building voicemail"); not yet
tried in the lab. How to set it up: [../voicemail.md](../voicemail.md). Step 8, visual voicemail,
is built too (2026-12-25): [m6.1-visual-voicemail.md](m6.1-visual-voicemail.md). Not built: the manual.

**Changed while building:**

- **SMPP client:** our own (`internal/smpp`), not a copy: that of vectorcore-mmsc is made for WAP push.
- **The own phone** is known by P-Served-User (`sescase=orig;regstate=reg`), not by P-Asserted-Identity as §3 says: another network can
  send any caller number, and a false one would open that user's mailbox. So listening needs an iFC. Option
  `access.trust_asserted_identity` for cores without it.
- **The mailbox is made at first use,** which includes the phone's message waiting subscription, not only the first message.
- **A number with a new owner** does not open the old mailbox, as long as the old subscriber has kept another identity.

 Background and the operator's list: `docs/roadmap.md` M6. How calls are
forwarded to voicemail today: `docs/plans/m2-voicemail.md`. Every open point has a default here (§6), so that
building does not have to wait.

## 1. What the specs ask

There is no 3GPP voicemail service: greetings, menus and storage are our design. These parts have a source:

| Part | What | Source |
|---|---|---|
| Which mailbox, and why | Request-URI `target=` (mailbox) and `cause=` (302, 404, 408, 480, 486, 487, 503); else History-Info | RFC 4458 §2; RFC 7044; TS 24.604 §4.5.2.6.2.2 |
| Answering | A terminating UA. The 200 has `automata` and, when it can record, `actor="msg-taker"` in Contact | TS 24.229 §5.7.2; TS 24.628 §4.7.2.9.8; RFC 3840, RFC 4596 |
| Who is calling | P-Asserted-Identity, from the core only. No password, no account | TS 24.229 §5.7.1.4 |
| Whether the user exists, and their other numbers | Sh-Pull of the public identities | TS 29.328 §6.1.1, §7.6.2 |
| Message waiting | SUBSCRIBE `message-summary`, NOTIFY with `Messages-Waiting`, `Message-Account`, `Voice-Message: new/old` | TS 24.606 §4.7.2.5; RFC 3842 §5; RFC 6665 |
| Message waiting by SMS | TS 23.040 §9.2.3.24.2, TS 23.038 §4, over SMPP to the SMSC | pinned: 23.040 V17.3.0, 23.038 V17.0.0, SMPP v3.4 Issue 1.2 |
| Keys | Telephone events | RFC 4733 |

## 2. What we have

- `internal/ua`: answers calls, hang-up, re-INVITE, session timers, SUBSCRIBE and NOTIFY.
- `internal/mixer`: RTP, G.722 and G.711, playing WAV files (M5). It gives telephone events and what a party says to
  nobody yet: both are new.
- `internal/sh`: asks for repository data and the MSISDN; the public identities must be added. The lab HSS has them
  (vectorcore-hss `internal/ims/shprofile.go`, Data-Reference 10).
- `internal/config`, `logs`, `mgmt`, `diameter`: a second program can use them as they are.
- The TAS already forwards to `mmtel.voicemail.uri`, with `cause=`, History-Info and, by option, `target=`.
- The iFC for message waiting is written (`docs/ifc.md`).
- vectorcore-smsc and vectorcore-mmsc have an SMPP client to copy, for the SMS step.

## 3. Proposed design

- **A program of its own:** `cmd/voicemail`, `roles/voicemail/`, its own config, web page and API. It shares only
  `internal/`. CLAUDE.md §6 knows only `roles/tas`, so it needs a line for this.
- **Mailbox:** one per subscriber: all public identities the HSS gives belong to it. Made at the first message. Operator
  option: every user, or a list. A call for a mailbox that may not exist gets 404.
- **Storage:** a directory per mailbox with the recordings as WAV and, beside each, a small JSON file (caller, time, length, new or
  old). Written to a temporary name and renamed, so a crash leaves no half message. No database and no new
  dependency; the list is read into memory at start. It sits behind an interface, so that a database or shared
  storage can replace it for operators with several servers.
- **Taking a message:** answer, greeting, tone, record until hang-up, `#`, silence or the longest time. Too short: thrown away.
  Mailbox full: say so before recording. The caller's number comes from P-Asserted-Identity; with Privacy `id` it is stored
  as withheld.
- **Listening:** the user calls the voicemail number. A call with the user's own P-Asserted-Identity and no `target=` or
  History-Info opens their mailbox. Keys: `1` play, `2` save and next, `3` delete, `0` greeting menu, `*` back. Operator
  option: PIN never (default), or always.
- **From another phone:** needs mailbox number and PIN; off by default, as it is what attackers try. Three wrong PINs end the
  call; a limit per mailbox and per caller.
- **Greetings:** the operator's default, the user's own recording. Prompts are WAV files in a directory per language, so that
  operators can replace them.
- **Message waiting over SIP:** at SUBSCRIBE, at each change and at expiry. After a restart phones subscribe again when their
  subscription runs out: subscriptions are kept in memory only.
- **Privacy:** the files are readable by the program's user only; no audio and no PIN in logs; PINs stored hashed; messages deleted after a
  set number of days; listening through the API is a separate right, off by default.
- **Limits, all config:** message length, messages per mailbox, days kept, calls at once.

## 4. Steps

1. `internal/mixer`: record a party (samples to a writer) and telephone events. Tests with known audio; fuzz tests.
2. Storage with its tests, a crash in the middle of writing among them.
3. `cmd/voicemail`: answer, greeting, record, store. Whole-program tests on local sockets, as for conferences.
4. Listening menu, own greeting, PIN.
5. Message waiting over SIP; Sh for the identities.
6. API, web page, counters, manual. **Lab test.**
7. Message waiting over SMS (SMPP). 8. Visual voicemail (GSMA TS.46 V3.0).

Steps 1 to 5 can be built and tested here without the lab. The first lab test needs prompts, a DNS name or address in
`mmtel.voicemail.uri`, and the message waiting iFC.

## 5. Risks

- **Prompts (solved 2026-12-25):** those of the FreeSWITCH project are in `sounds/`. Before: menus are testable with silence or tones, but not usable. Recorded or generated prompts are needed
  before users hear it; their licence must allow giving them to other operators.
- **The `sip:` address of voicemail and the core:** as for conferences, a plain address of the server should work; the S-CSCF
  sends other domains straight there.
- **Phones and MWI:** no capture yet shows our phones sending the SUBSCRIBE (`m2-voicemail.md` §5 question 1). SMS is the
  fallback.
- **Law:** how long recordings may be kept, and who may listen, is the operator's to settle; hence the settings.

## 6. Defaults taken, all changeable

| Point | Default |
|---|---|
| Storage | Files, no database, behind an interface |
| Who has a mailbox | Every user of the HSS |
| PIN from the own phone | Not asked |
| From another phone | Off |
| Message waiting | SIP first, SMS as its own step |
| Who pays for a call forwarded to voicemail | As set today: `charging.charge_voicemail` |
| User settings (PIN, greeting on or off) | On the voicemail server, not in the HSS |
