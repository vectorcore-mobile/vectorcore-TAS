# Roadmap — vectorcore-tas

Draft of 2026-12-09, collected from the vectorcore-IMS roadmap (`temp/roadmap.md` there), its
HANDOFF, the `OPEN:` comments in its S-CSCF and I-CSCF, and the operator's decisions. Nothing
here is planned in detail or approved for coding: each item needs a plan and the operator's
go-ahead (HANDOFF §8).

Status words: **Decided** (operator said yes), **Open** (a question to answer), **Depends**
(waits for work in another repo).

## 1. Shape of the TAS

- **Decided (2026-12-07, 2026-12-08):** our own TAS, one program with three modules: local
  numbering, MMTel services, caller ID dips (CNAM).
- **Decided (2026-12-09):** its own repository (this one), talking to the core only over ISC.
- **Each module has its own on/off setting and its own iFC.** Each iFC names its own `ServerName`
  URI, told apart by a URI parameter (decided 2026-12-10), and the TAS picks the module from the
  topmost Route (TS 24.229 §5.4.3.2 step 5 a)). Not `ServiceInfo`: the S-CSCF sends it only in
  the third-party REGISTER (TS 23.218 §6.9.2.5). So the S-CSCF sends a call to the TAS at the right point
  for each service. One AS hosting several services is how large vendors ship it (Rhino VoLTE
  TAS has number analysis built in; Ericsson's MMTel AS does normalisation).
- **Failure handling per module:** each iFC has its own DefaultHandling. Local numbering and
  CNAM can let the call go on when the TAS does not answer (SESSION_CONTINUED); barring may need
  to stop it (SESSION_TERMINATED). One TAS for everything means one outage affects all three.
- **Not in the TAS (decided 2026-12-08):** the number portability (LNP) dip. It goes in a BGCF
  in vectorcore-IMS, because the BGCF comes after the TAS, sees the final number after any
  forwarding, and sees only off-net calls (TS 23.228 §4.18.1 allows the S-CSCF, BGCF or MGCF).
- **Open:** proxy or B2BUA per module (TS 24.229 §5.7.4 vs §5.7.5).

| Module | Side | Runs | Source |
|---|---|---|---|
| Local numbering | Originating | First, so every later step sees an E.164 number | TS 23.228 §4.2.2, TS 24.229 §5.7.1.7 |
| MMTel services | Both | After local numbering | TS 24.173 and per-service specs |
| Caller ID dips (CNAM) | Terminating | Before the phone rings; caller name into the display name | TS 24.196; the CNAM provider's interface |

## 2. Milestones (suggested order)

In vectorcore-IMS's overall order, the TAS local numbering module is second, after the lab
tests of what is already built; MMTel and CNAM come after the BGCF and the Yate checks.

### M0 — skeleton (built 2026-12-10)
`cmd/tas`: config, SIP on UDP and TCP, OPTIONS, logs, health/version API. Model:
vectorcore-IMS `cmd/scscf/main.go`. Config example `config/tas.example.yaml`; lab config
`temp/lab/tas.yaml`.

### M1 — local numbering module (Decided: first module; built 2026-12-10, lab-tested 2026-12-11)
- **Why:** TS 23.228 §4.2.2 puts the analysis and translation of numbers in non-international
  format in "an Application Server in the subscriber's Home Network", reached by iFC on the UE's
  local indication (`phone-context` or an operator prefix). TS 24.229 §5.7.1.7 gives the
  procedures (§5.7.1.7.1 interpretation, §5.7.1.7.2 translation; §5.7.1.7.1 NOTE 2 names it the
  "local numbering AS").
- **Does:** home-local and geo-local numbers (by `phone-context`, operator prefix or policy) to an
  international tel URI or a globally routable SIP URI; 10- and 7-digit dialling by the
  caller's area; short codes (`*86`, 411, 611). On failure, by local policy, "an appropriate
  SIP response" or the Request-URI left unmodified (§5.7.1.7.2). The core's notes mention 484
  for incomplete numbers: check against the spec before using it.
- **Must not:** see emergency numbers (the P-CSCF sends them to the E-CSCF); see
  supplementary-service codes (iFC precedence, §5.7.1.7.1 NOTE 2).
- **Open:** where the caller's area comes from; the rule format; §5.7.1.7.2 roaming cases
  (geo-local numbers of a visited network, `+g.3gpp.home-visited`) in or out of scope.
- **Replaces:** the S-CSCF lab quirk `routing.local_number_analysis` (vectorcore-IMS
  `docs/quirks.md`). Once the module works in the lab, switch the quirk off there; removing it
  from vectorcore-IMS is a change in that repo (ask first).

### M2 — MMTel services (plan: `docs/plans/m2.md`; M2.1 call forwarding built 2026-12-11)
- **Why:** the Asterisk TAS plus vectorcore-xcap-Asterisk covers only call forwarding always,
  call waiting and hiding caller ID (fixed no-reply timer 20 s, no barring).
- **Missing today:** forwarding on busy, no answer and not reachable; barring; the rest of
  MMTel.
- **Specs:** TS 24.173 (overview), 24.604 (CDIV), 24.607/24.608 (OIP/OIR, TIP/TIR), 24.610
  (HOLD), 24.611 (ACR/CB), 24.615 (CW), 24.605 (CONF), 24.629 (ECT); profiles GSMA IR.92 and
  NG.114; Ut/XCAP TS 24.623. All pinned (`docs/specs.md`).
- **Decided (2026-12-11):** XCAP moves into the TAS (TS 24.623 §5.2.3.1); service data in
  SQLite (changed 2026-12-21, below); proxy first, B2BUA when a service needs one; Diversion
  for the PSTN is the media gateway's job.
- **Changed (2026-12-21): service data moves to the HSS** as Sh repository data (TS 29.364 §5:
  with AS interoperability, "the Service Data attached to a user shall be stored in the HSS").
  The HSS side is built first (vectorcore-hss `temp/PLAN-sh-repository-data.md`, items SH-0 to
  SH-5); the TAS then moves from its own SQLite to Sh. SQLite stays in use until the HSS side is
  lab-tested. **Plan agreed 2026-12-22: `docs/plans/m2-sh.md`** (HSS side lab-tested and merged;
  SQLite removed, not kept as an option; operator decisions there). **Built and lab-tested
  2026-12-22 on branch `dev`** (all plan steps pass). TAS work:
  - an Sh client: UDR, PUR, SNR, and answering PNR (TS 29.328 §6.1, TS 29.329); copy
    `internal/diameter` from vectorcore-IMS with an `ORIGIN.md`;
  - `roles/tas/store` on Sh only (SQLite removed, decided 2026-12-22);
  - translation between the phone's simservs document (Ut, TS 24.623) and the `MMTelServices`
    document stored under Service-Indication "MMTEL-Services" (TS 29.364 §7.2.0, §7.2.1): each
    service is a `complete-<service>` element with the user part and an operator part
    (`operator-<service>`, e.g. `authorized`); the voicemail defaults stay in TAS config (the
    operator part has no forwarding rules; decided 2026-12-22, plan §1);
  - sequence numbers on every update (TS 29.328 §6.1.2.1); PUR answers 4101 / 5105 handled;
  - subscription after download (TS 29.364 §8.1 "should"), PNR applied to the cached data;
  - alias groups: the HSS keys the data per IMS subscriber, which closes the alias `OPEN:` in
    `roles/tas/store` in practice;
  - HSS facts to build against: Notif-Eff supported (the TAS may leave it out and send one
    Service-Indication per request); the TAS's Origin-Realm must be the HSS's own OriginRealm
    or listed in its `ShAuthorizedRealms` (every Sh right, else 5102/5103/5104); 64 KiB limit
    per Service-Indication (5008); a UDR for repository data must carry a Service-Indication
    (5005 otherwise).
- **M2.2, Ut/XCAP in the TAS:** plan `docs/plans/m2.2-xcap.md`. **Built and lab-tested
  2026-12-22 on branch `dev`** with an iPhone (CFU on/off, local forward-to number, web UI ↔
  phone). CW and OIR settings are stored only; the TAS acts on OIR from M2.3.
- **M2.3, caller ID (OIP/OIR) and connected ID (TIP/TIR):** plan `docs/plans/m2.3-identity.md`
  (draft 2026-12-22, questions open). **Moved to the end of the M2 list** (operator,
  2026-12-22): the iPhone already hides its caller ID itself (anonymous From, Privacy `id`), so
  what is left for the TAS is a small use case. The name M2.3 is kept.
- **M2.4, communication barring (ICB, ACR, OCB):** plan `docs/plans/m2.4-barring.md` (draft
  2026-12-22): all of TS 24.611, set from the web UI (phones keep barring local), no password.
  **Built and lab-tested 2026-12-22 on branch `dev`**, incoming and outgoing; roaming conditions wait for
  a source.
- **M2.5, communication waiting and hold:** plan `docs/plans/m2.5-cw-hold.md` (2026-12-22):
  built and lab-tested, the phone does most of both. Put off, noted in its §5 (operator, 2026-12-22): the timer
  for waiting calls, hold on PSAP callbacks, lower bandwidth for held calls.
- **M2.6, conference (CONF):** plan `docs/plans/m2.6-conference.md` (2026-12-22). **Built;
  merging lab-tested 2026-12-23** with two iPhones and an outside caller (plan §7: known problem
  with the Nokia 225 4G). API and web page built and
  lab-tested 2026-12-23. Mixed in the TAS in HD (G.722; decided 2026-12-22); **AMR-WB in the TAS itself is kept for
  later** (plan §6). Call transfer (ECT) was to be a step of its own after it.
- **Call transfer (ECT): on hold** (operator, 2026-12-23; TS 24.629, IR.92 §2.3.11, consultative only).
  - Optional for the network in IR.92 ("the UE must and IMS core network can support").
  - Needs the TAS in the signalling path of every call of a user who has it (TS 24.629 §4.5.2.4.1.1),
    and third party call control (TS 24.628).
  - No phone here is known to offer it. Little use expected.
  - Nearly the same today: `mmtel.conference.end_when_creator_leaves: false`; merge, then hang up.
    The audio stays in the TAS, and the setting is for all users. Not lab-tested with phones.
  - Look again when business customers ask for transfer, or a phone shows a transfer button.
- **Communication Deflection (CD):** on the roadmap (operator, 2026-12-22), order not set. Part of
  CDIV (TS 24.604 §4.2.1.6), not in IR.92; left out of M2.1.
- **Open:** terminating domain selection (T-ADS) needed or not.
- **Voicemail and MWI** (plan: `docs/plans/m2-voicemail.md`, 2026-12-15): before M2.2. An
  outside voicemail server (Asterisk or similar) reached by a PSI subdomain; MWI by iFC to it
  (TS 24.606); TAS work: voicemail address, starting rules, the diversion-limit option, mailbox
  access codes.
  Our own voicemail server: M6 below; an outside server stays possible.
- **Conference (TS 24.605) needs no PSI setup** (corrected 2026-12-22): the TAS answers the call to the
  conference factory URI itself when it comes by the user's originating iFC (M2.6 plan §4).
- **Media:** conferences are mixed in the TAS (decided 2026-12-22, M2.6 plan). Announcements:
  M5 below.
- **Forwarded calls to the PSTN:** Yate (the MGCF) does not map History-Info to the ISUP
  redirecting number. Decided 2026-12-11: the TAS sends History-Info only; Yate is to convert
  (a change in the Yate repository).

### M3 — caller ID dips (CNAM)
Notes only: **no build yet** (operator, 2026-12-23). No plan written.
- **Why:** show the caller's name on incoming calls from outside our network.
- **Decided (operator, 2026-12-23):** the TAS is built for many operators, so it supports three lookup
  methods, chosen in the config: **HTTP(S) API**, **SIP SUBSCRIBE/NOTIFY** and **ENUM**.
- **The lookup has no standard:** TS 24.196 V17.0.0 §4.3.3.1 puts the interfaces to the data sources
  "outside the scope of this document". What each method can be built from (read 2026-12-23):
  - **HTTP(S):** every provider has its own. Bandwidth: one GET with account, password and number, the
    answer body is the name; `test` gives a random name without charge
    (dev.bandwidth.com/docs/voice/cnam-per-dip; it announces a new API with bearer tokens). Telnyx:
    Number Lookup API. So URL, authentication and where the name is in the answer must be config.
  - **SIP SUBSCRIBE/NOTIFY:** no RFC; several vendors use one format, said to come from BroadSoft (2004).
    Bandwidth's description (support article 12823333): SUBSCRIBE with `Expires: 0`, `Event: cnam`
    (optional `request-id`), body `application/calling-name-info` with `Calling-Party`; NOTIFY with
    `Calling-Name-Status`, `Calling-Name`, `Presentation-Indicator`. The NOTIFY can come before the 200.
  - **ENUM:** draft-ietf-enum-cnam-08 (2008, expired): NAPTR service `E2U+pstndata:cnam`, the name in a
    `pstndata:` URI. `internal/resolve` has ENUM for SIP URIs only. OPEN: which providers offer it, and
    whether they follow the draft.
  - SS7/TCAP (GR-1188) is left out: it needs SS7 links.
- **What the spec does define** (TS 24.196 §4): the number comes from P-Asserted-Identity or From, by
  operator policy; the name goes into the display name of From or P-Asserted-Identity toward the phone;
  lookup failed or timed out: "Unavailable", by local policy; presentation not allowed (Privacy `id`,
  `user` or `header`): "Anonymous". More about the caller (eCNAM metadata) goes in Call-Info.
- **Names from the trunk already work** (lab-tested 2026-12-23, iPhone): the IBCF settings per trunk
  `accept_identity` (keeps P-Asserted-Identity) and `from_as_identity` (makes it from From when there is
  none), vectorcore-IMS af69f8c and 8149a83. The iPhone did not show the name while only From had it, so
  M3 should put a looked-up name in P-Asserted-Identity.
- **To settle in the plan:** time limit for a lookup, so that it never holds up a call; keeping results,
  and for how long; no lookup for our own users, withheld numbers, or calls that already carry a name;
  a second method when the first fails, or not; a stand-in server for lab tests.
- **Enhanced Calling Name (eCNAM)** belongs here (operator, 2026-12-22): TS 24.173 §6.23, TS 24.196;
  optional, not in IR.92 table 2.1.
- **Related, not decided:** names signed by the calling side (RFC 9795, July 2025) need no lookup.
- **Not here:** setting a user's own caller name is HSS and IMS core work (operator, 2026-12-23).
- **Safety:** dips may cost money per query: never against a paid provider without approval.

### M4 — Ro online charging (Decided 2026-12-21: a TAS module)
- **Plan:** `docs/plans/m4-ro.md`, agreed 2026-12-23. **Built and lab-tested 2026-12-23**
  with CGRateS (`docs/cgrates/`); the low-credit warning is left for later.
- **Checked against the specs:** Ro runs between the OCS and an AS, the MRFC or the IMS-GWF
  (TS 32.260 §4.3, §5.3.2); for the MMTel AS also TS 32.275 §4.3.
- **Decided (operator, 2026-12-23):** the caller pays, and a user who forwards pays for the
  forwarded part; the OCS decides prepaid or postpaid; the module's iFC decides whose calls are
  charged; refuse or let through when the OCS is down is a config option; at the end of the credit
  the TAS hangs up. The lab OCS is CGRateS, through the DRA.
- **The TAS becomes a B2BUA for charged calls** (TS 24.229 §5.7.5.3), with the code of the IBCF.
- **Kamailio bug #3807** (device identity sent as MAC, not IMEISV) is avoided; plan §3.3.
- **Later, optional:** SMS charging (operator, 2026-12-23: not now; TS 32.274, not pinned), and a
  warning tone or announcement before the credit runs out (TS 32.281).

### M5 — announcements (Decided 2026-12-24; next after the XCAP login works)
**Plan:** `docs/plans/m5-announcements.md` (2026-12-24), steps 1 to 4 ("cannot be completed", "not available") **built
2026-12-24, not yet lab-tested**; off by default. So are the messages for outgoing barring, no credit and
refused anonymous callers; "call is being forwarded" and the low-credit warning are not built. The operator's answers to its §6 are open.
- **Decided (operator, 2026-12-24):** an announcement module in the TAS, built before the voicemail server (M6), which
  uses the same player for its greetings.
- **Standard:** TS 24.628 V17.0.0 §4.2 (common procedures). Optional for the network; the MMTel specs refer to it
  for forwarding (TS 24.604), barring (24.611), call waiting (24.615) and hold (24.610).
- **What to play** (each with its own on/off setting):
  - first: "cannot be completed as dialed" (invalid or incomplete number); "not available" (phone off or no
    coverage, and no voicemail);
  - then: call is being forwarded; barred or anonymous caller refused; not enough credit, and the low-credit warning
    (M4, TS 32.281); call waiting; music or a message on hold.
- **How, for a refused call:** early media with P-Early-Media (RFC 5009), then the normal error response with a
  Reason header (TS 24.628 §4.2, call rejected). Phones must support it (IR.92 §2.2.7). The spec also allows
  answering the call to play the message: not proposed, the caller could be charged.
- **The spec does not say which error gets which message** (§4.2 NOTE: triggers are out of its scope): a table in the
  config, with the operator's own recordings and languages.
- **Limits:** only calls that pass through the TAS; a call the core refuses earlier gets nothing from us. Never
  emergency calls.
- **To settle in the plan:** not playing ours when the other network already plays its own; invalid
  numbers, which today go on unchanged to the core's default route for its announcement (`docs/plans/m0-m1.md`); how
  often a message repeats and its longest time; the file format; which iFC brings the calls in.
- **To reuse:** RTP, G.711 and G.722 of `internal/mixer`, and `internal/ua`. New: playing files, early media.

### M6 — voicemail server (Decided 2026-12-24; after the announcements, M5)
**Plan:** `docs/plans/m6-voicemail-server.md` (2026-12-24), with defaults for the open points. **Taking messages, listening by
  phone, message waiting over SIP and SMS, the API and the web pages are built** (2026-12-25, `docs/voicemail.md`). Taking messages,
  listening by phone and the message waiting SMS work in the lab (2026-12-25); message waiting over SIP is not yet tried there.
  **Visual voicemail** is built as well (2026-12-25, `docs/plans/m6.1-visual-voicemail.md`), not yet tried in the lab. Recordings: `sounds/`. Manual: chapter 11.
- **Decided (operator, 2026-12-24):** a program of its own in this repository, separate from the TAS
  (its own binary, config and host if wanted). To the TAS it is what an outside voicemail server is today: a
  forwarding target (`mmtel.voicemail.uri`), so other operators can still use their own.
- **No standard for the service itself:** 3GPP has no voicemail service (`docs/plans/m2-voicemail.md`
  §2.1). Greetings, menus and storage are ours to design; the interfaces below have specs.
- **Wanted (operator's list):**
  - **Taking messages:** answer the forwarded call, play a greeting, record. Mailbox from `target=` (RFC 4458) or
    History-Info; the reason (busy, no answer, not reachable) from `cause=`.
  - **Greetings:** a default one, and custom ones the user records.
  - **Storage:** a local database for the list of messages plus audio files, or an IMAP server. Proposal, not decided: our own
    database and files; IMAP then is only a way for phones to read them (visual voicemail).
  - **Message waiting over SIP:** SUBSCRIBE/NOTIFY `message-summary` (TS 24.606, RFC 3842); the iFC is in
    `docs/ifc.md`. IR.92 §2.3.5: the phone must support it, the network can.
  - **Message waiting over SMS:** the voicemail server sends an SMS to the SMSC over SMPP. The content is defined in
    TS 23.040 V17.3.0 §9.2.3.24.2 (Special SMS Message Indication: voice, number of messages 0 to 255; 0 removes the
    icon) and TS 23.038 V17.0.0 §4 (data coding groups 1100, 1101, 1110: waiting or not, without a number).
    §9.2.3.24.13 (Enhanced Voice Mail Information) can also describe single messages; optional.
  - **Visual voicemail over IMAP:** GSMA TS.46 V3.0 (2025), which follows the OMTP specification. The phone turns it
    on by SMS, gets its IMAP login in a STATUS SMS and news in SYNC SMS, and reads the messages over IMAP. So it needs
    IMAP **and** SMS in both directions. Built, 2026-12-25.
    - Android has a client (source.android.com, "Visual voicemail"): OMTP 1.1, core features only, and
      the carrier settings for our network must be on the phone (`KEY_VVM_TYPE_STRING`,
      `KEY_VVM_DESTINATION_NUMBER_STRING`).
    - OPEN: iPhone: no public Apple specification found; it depends on the carrier. Do not count on it.
- **No account per user on the server** (operator's question, 2026-12-24):
  - Who is asking: the core has already checked the phone at registration, and the request carries P-Asserted-Identity, which
    the AS shall take as authenticated (TS 24.229 §5.7.1.4 b) i); TS 24.606 §4.7.2.5 uses it for the MWI SUBSCRIBE). No
    password. Only from the core's addresses: anyone else could write the header themselves.
  - Whether the user exists, and which numbers are theirs: Sh-Pull (TS 29.328 §6.1.1), with MSISDN (17) and
    IMSPublicIdentity (10), so all of a user's identities reach one mailbox (TS 24.606 §4.4.3.1: operator policy).
    `internal/sh` needs IMSPublicIdentity added.
  - The mailbox is made at first use. Operator option: for every user, or only for chosen ones (TS 24.606 §4.5.1:
    MWI is provided "after prior arrangement with the service provider"). No spec found for making a mailbox: our design.
  - Settings (voicemail on or off, PIN, limits): operator option, on the voicemail server or as Sh repository data under a Service-Indication of our own
    (§7.6.1), as the TAS does for MMTel; messages and greetings stay on the server.
  - The HSS must allow the voicemail server in its AS permission list (TS 29.328 §6.2).
  - Agreed by the operator, 2026-12-24.
  - Visual voicemail is the exception: IMAP needs a login, which the server makes itself and sends in the STATUS SMS.
- **Also needed, not on the list:** listening by phone (call in, menu by keypad: DTMF, RFC 4733), a PIN and
  when it is asked, limits (message length, mailbox size, how long messages are kept), a web page and API.
- **To reuse** (read 2026-12-24; copy with `ORIGIN.md`):
  - here: `internal/sip`, `txn`, `transport`, `ua` (answers calls, handles SUBSCRIBE/NOTIFY), `sdp`, and RTP, G.711 and
    G.722 from `internal/mixer`. Playing files comes from M5. New: recording, DTMF.
  - vectorcore-mmsc: `internal/smpp` is an SMPP client with reconnect, but its submit is made for WAP push (fixed
    data coding and service type). `internal/store` keeps files on disk or S3.
  - vectorcore-smsc: `internal/smpp/client`, and `internal/codec/tpdu` for the 23.038 alphabets. Its code passes
    the data coding byte on unchanged; whether a message waiting SMS reaches a phone right is to be tested.
- **To settle in the plan:** storage; which message waiting method, or both, per operator; who may have a mailbox;
  privacy of recordings (encryption, deletion); layout in this repository (CLAUDE.md §6 knows only the TAS);
  who pays for the call (`charging.charge_voicemail`, M4).
- **Before coding:** pin TS 23.040, TS 23.038, GSMA TS.46 and SMPP in `docs/specs.md`. All are pinned; TS.46 V3.0 came from
  the operator on 2026-12-25.
- **Suggested order:** take messages and listen by phone; message waiting over SIP; message waiting over SMS; visual voicemail.

## 3. Later

- **Service codes (idea, 2026-12-22, not decided):** let phones without XCAP change their
  settings by dialing a code (US style, such as `*72` + number for call forwarding on and `*73`
  for off). The phone sends these as ordinary calls, so the TAS would recognise the code on
  the originating side, before local numbering, change the setting through the MMTel module
  (same HSS data as the web UI and XCAP), and end the call itself. A separate step, not part
  of the numbering module, with the codes in config. GSM-style codes (`**21*…#`) are not
  calls: phones send them over XCAP. Open: sources (TS 24.238 SIP-based user configuration;
  ATIS/NANPA vertical service codes; neither pinned or read yet); what the caller hears (a
  confirmation tone needs media the TAS does not have; without it only a SIP final response);
  which codes users dial today (Asterisk dial plan).
- **Customized Alerting Tones (CAT, custom ringback):** the caller hears a tone or recording
  chosen by the called subscriber instead of normal ringback (added 2026-12-22, operator). A
  standard MMTel service (TS 24.173 §6.19, specified in TS 24.182) but optional: not in IR.92
  table 2.1. Waits for the media decision (MRF or media in the TAS, M2 above). Before
  designing: pin and read TS 24.182.
- **More optional MMTel services** (chosen 2026-12-22, operator; none is in IR.92 table 2.1; order
  not set; pin and read each document before designing):
  - **Flexible Alerting (FA):** TS 24.173 §6.16, specified in TS 24.239.
  - **Multi-Device and Multi-Identity (MuD/MiD):** TS 24.173 §6.24, specified in TS 24.174.
  - **USSD using IMS:** TS 24.173 §6.22, specified in TS 24.390; its use is subject to policy in
    TS 23.221 (§6.22 NOTE). **First step built 2026-12-25; `*135#` works in the lab with a Sonim XP5800, 2026-12-26** (operator: start with the user's own number):
    module `ussd`, codes with a fixed text from the configuration, `{number}` for the user's number (`roles/tas/ussd`, `docs/ifc.md`).
    - Later: menus (questions to the user, INFO), an HTTP interface to the operator's own system, codes changed in the web UI,
      USSD started by the network (§4.5.5; the phone must have registered `g.3gpp.nw-init-ussi`).
    - ref: the operator's Kamailio, a copy of github.com/carstenbock/ussd-poc (no licence, nothing copied): `*135#` worked with a phone there.
    - **Balance** (operator, 2026-12-26): `{balance}` in a text, asked from the OCS over Ro (`internal/ro/balance.go`), and `enabled` on each code. Built;
      tested with CGRateS on a development machine, lab test open.
    - Lab, 2026-12-26: the PCRF did not refuse the session whose only stream has port 0. The P-CSCF needs vectorcore-IMS 7020af0. A Nokia 225 and
      iPhones (X, 16) do not get an answer: no USSD request from them was seen.
- **XCAP authentication (GBA):** built 2026-12-24 (`xcap.authentication: gba`, with the separate
  vectorcore-BSF), `docs/plans/xcap-auth.md`. Lab, 2026-12-24: an iPhone 16 logged in and read its
  settings; changes, restarts and the refusal of another user's settings are still to be tested. With `none`, the default,
  XCAP is protected by source address ranges only.
- **Another user's settings must be refused:** `cmd/xcapcheck` (`docs/xcapcheck.md`) checks it as a phone with a test SIM.
  Built 2026-12-24, tested against stand-ins only; **not yet run in the lab** (needs a test subscriber and the operator's OK).
- **HSS: optional additions for the XCAP login** (vectorcore-hss; operator, 2026-12-24: later). The login works in the
  lab without HSS changes. Ask before changing the HSS.
  - User security settings (GUSS, TS 29.109 Annex A) in the Zh answer: the user's identities, for
    `xcap.gba.users_from: guss`. The TAS and the BSF support it already.
  - A list of the realms that may ask over Zh, as `ShAuthorizedRealms` does for Sh.
- **MME: tell phones "SMS only"** (vectorcore-mme). An iPhone X goes to SOS when Call
  Forwarding is opened: it asks for CS fallback instead of using XCAP, the MME refuses (cause 18), and the radio link is
  lost. The MME accepts the combined attach without saying "SMS only", which TS 24.301 §5.5.1.3.4 requires when
  SMS is all it offers (with a non-broadcast LAI for SMS in MME).
  - **Tried and taken back** (vectorcore-mme `dev` a358416, 2026-12-25), for every phone, with a non-broadcast LAI. In the lab the iPhone X
    stayed on the network, but the Nokia 225 no longer asked for its IMS connection, and the Sonim XP5800 registered with IMS but placed no
    calls (cause not confirmed). To be rethought (operator); not known whether "SMS only" or the LAI is the trigger.
  - Not proven that it stops the SOS, or that the iPhone X then uses XCAP. Risk: phones without working VoLTE may turn
    LTE off (§4.3). Test the Nokia and the Sonim too, and SMS on and off IMS.
  - Until then: do not open Call Forwarding on the iPhone X; use the web UI.
- **Rf offline charging:** candidate (vectorcore-IMS roadmap, 2026-12-21: "Charging is something
  we need to work on"). Not decided.
- **Charging IOIs:** the core sends a type 3 `orig-ioi` to the AS. To decide: what the TAS
  answers in `term-ioi` (TS 24.229 §4.5.4, §7.2A.5.2.1; the core uses the home domain for all
  types) and whether it keeps received IOIs for charging records.
- **Web UI and API:** same direction as the core (per-element UI, dark ops-console look).
  Started 2026-12-11 for testing M2.1: `web/` copied from vectorcore-IMS, with overview, call
  forwarding (form, XML, trial call), settings and logs. Login undecided (OIDC via Entra ID
  suggested); until then the API and UI are open to anyone who reaches `api.listen`.
- **Deployment:** one TAS or several, storage (no database by default, pluggable later), as
  undecided for the core.
- **Release automation** on GitHub (later, as for the core).
- **IPv6** (planned for the core, not started).

## 4. Depends on vectorcore-IMS (work in the core the TAS needs)

From the `OPEN:` comments in vectorcore-IMS (`roles/scscf/as.go`, `routing.go`,
`roles/icscf/terminating.go`) and its roadmap. Each is a change in that repo.

| Needed for | Core work | Where |
|---|---|---|
| CDIV: originating services of the forwarding user | **Done** (vectorcore-IMS 5b3975d, 2026-12-11): ORIGINATING_CDIV session case; `orig-cdiv` in P-Served-User (RFC 8498) | S-CSCF, TS 24.229 §5.4.3.2 step 5 b), §5.4.3.3 step 3 b) |
| CDIV not logged in (CFNL); services for users who are not registered | **Done** (vectorcore-IMS 5b3975d): profile of unregistered users (SAR UNREGISTERED_USER), TERMINATING_UNREGISTERED iFCs, `regstate=unreg` | S-CSCF, §5.4.3.2, §5.4.3.3 |
| Conference factory, voicemail, announcements | **Done** (vectorcore-IMS a05f192, 2026-12-13): PSI subdomains routed straight to the AS (`ims.psi_subdomains`), type 3 IOI (`ims.ioi`). Not done there: fe-addr, storing the AS's term-ioi; PSIs in the HSS not checked | I-CSCF §5.3.2.1 step 3 |
| Calls the TAS starts (dial-out, callback) | **Done** (vectorcore-IMS dc65001, c69d0ae, 2026-12-13): originating requests from an AS (`orig`) through the I-CSCF, served user registered or not. Not done there: S-CSCF reselection for them | I-CSCF §5.3.2.1A; S-CSCF §5.4.3.2 |
| P-Served-User from outside the trust domain | **To do** (noted 2026-12-25): the I-CSCF should remove it (TS 24.229 §4.4.9), as the IBCF does. Our voicemail server does not depend on it (`ims.s_cscf`) |
| Service checks | P-Asserted-Service and the check of subscribed services | S-CSCF §5.4.3.2 steps 4B–4D, §5.4.3.3 steps 3C, 3D |
| GRUUs (TS 24.229 §5.7.1.8) | GRUU support | S-CSCF (§5.4.3.3 step 3 b) not supported) |
| Record-route per service | Today one switch (`isc.record_route`) for all ASs | S-CSCF §5.4.3.2 step 13 b) |
| A module acting as a proxy | Default handling when an AS proxies and sends no response (OPEN in `as.go`: the core ends the wait when the request comes back) | S-CSCF §5.4.3.2 a) |
| Module selection | One iFC per module, each `ServerName` with its module URI parameter, provisioned in the HSS (stores iFC XML as written) | HSS |
| Local numbering | Switch off, later remove, the S-CSCF quirk `routing.local_number_analysis` | S-CSCF |

## 5. Lessons from the Asterisk TAS

- Asterisk needed `rewrite_contact=no` toward the core, or ACK and BYE went to the core's
  ephemeral TCP port (vectorcore-IMS lab, 2026-12-05). Our TAS must put a reachable Contact in
  what it sends.
- With `rewrite_contact=yes` on the TAS, BYEs went around the P-CSCF and calls stayed open there
  (I-CSCF lab test, 2026-12-05).
- Asterisk latches onto where RTP comes from (symmetric RTP); phones do not. A media bug in the
  core was hidden on calls through Asterisk because of it. If the TAS ever handles media, test
  with phones, not only with Asterisk.
- Asterisk's dial plan matches 10- and 11-digit numbers and adds the country code: the starting
  point for the local numbering rules (a reference, not a source).
