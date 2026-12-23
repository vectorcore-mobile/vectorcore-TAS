# Plan — M4: online charging over Ro

Agreed with the operator on 2026-12-23. Clause numbers refer to the versions pinned in
`docs/specs.md`: TS 32.299 V17.1.0, TS 32.260 V17.5.0, TS 32.275 V17.3.0, TS 32.240 V17.11.0,
TS 24.229 V17.19.0, and RFC 4006 (the credit-control RFC TS 32.299 names; RFC 8506 replaced it at
the IETF, but the pinned TS does not refer to it).

The TAS asks an online charging system (OCS) for time before a call, renews it during the call,
reports what was used and ends the call when the OCS says so. It works with any OCS that speaks
Ro; the lab OCS is CGRateS.

## 1. Operator decisions (2026-12-23)

| # | Question | Decision |
|---|---|---|
| 1 | Who pays | The caller for the call; a user who forwards, for the forwarded part. Each has its own Ro session and its own switch |
| 2 | OCS down | A config option (`failure_handling`, §3.5). A value from the OCS wins |
| 3 | Credit gone during a call | Hang up. A warning tone or announcement before the end comes later (step 8) |
| 4 | SMS | Not now; on the roadmap as an option |
| 5 | Path to the OCS | Through the DRA |
| 6 | Prepaid or postpaid | The OCS decides, per account. The TAS does the same for both and has no such setting |
| 7 | Whose calls are charged | Those the HSS profile sends to the charging module: its own iFC, per user and per session case, as for the other modules; plus one on/off setting for the module |
| 8 | Time asked for per request | 60 s, renewed 10 s before it runs out; both config. Operator's choice, no spec gives values |
| 9 | Conferences | Each party the owner brings in is charged like a call of its own, as Verizon and Etisalat do. TS 32.275 §5.1.1.11 leaves the basis to the operator; after a merge the charge goes on although the owner's separate call has ended |
| 10 | Part of a second at the end of a call | Not counted, no rounding up. Operator's choice: no clause found says how |
| 11 | Calls forwarded to voicemail | Not charged to the forwarding user, with a config option to charge them. The OCS is not asked, so voicemail works without credit and when the OCS is down. Operator's choice: most operators are expected not to charge |
| 12 | The caller's answer when a forwarding user has no credit | 480. The spec names no code, only that the caller must not learn the reason (§3.6) |
| 13 | The answer to a caller without credit | 403 by default, 603 as a config option (`refusal_code`), for the iPhone's behaviour in a network without 2G/3G (§3.6) |

## 2. Shape

- **The TAS becomes a B2BUA for charged calls** (TS 24.229 §5.7.5; call release §5.7.5.3): a proxy
  cannot send BYE to both sides. Other calls stay on the proxy. The code is `internal/b2bua` of
  vectorcore-IMS, which its IBCF uses, copied with an `ORIGIN.md`.
- **One module, `charging`,** invoked by its own iFC after local numbering and barring, so the OCS
  sees the `+` number and barred calls never reach it. Session cases: originating (the caller
  pays) and ORIGINATING_CDIV (the forwarding user pays, TS 32.275 §5.1.1.7).
- **DefaultHandling** of the iFC should be SESSION_TERMINATED for prepaid users: otherwise calls go
  on uncharged when the TAS is down. A user with no charging iFC is not charged, without an error.
- `internal/ro`: the credit-control client (messages, session state), with no TAS or IMS logic.
  `roles/tas`: what is charged, to whom, and what happens to the call.

## 3. The Ro details

### 3.1 Which document applies

| Call | Service-Context-Id | Service-Information |
|---|---|---|
| Caller pays | `17.32260@3gpp.org` | IMS-Information |
| Forwarding user pays | `17.32275@3gpp.org` | IMS-Information and MMTel-Information |

TS 32.299 §7.1.12: at least `"Release"."service-context"@"domain"`. TS 32.275 §4.3: basic call
charging follows TS 32.260, supplementary services TS 32.275; §6.3.1.4: over Ro only CONF, CDIV,
ECT, FA and CUG are reported. So an OCS set up only for `32260@3gpp.org` needs rules for the second.

### 3.2 When a request is sent (TS 32.260 §5.3.1, §5.3.2.2)

| Event | CC-Request-Type | Units |
|---|---|---|
| INVITE | INITIAL (1) | requested |
| 200 OK to the INVITE | UPDATE (2) | used 0, requested |
| Before the granted time ends, or Validity-Time over, or a RAR | UPDATE | used since the last report, requested |
| BYE, CANCEL, a failed call, final units used up, an ASR | TERMINATION (3) | used since the last report |

- Used time counts from the answer (RFC 4006 §5.3: "from the point when the service became
  active"), so ringing is reported as 0. Validity-Time can still run out while it rings.
- The renewal goes out when what is left falls below `Time-Quota-Threshold` (TS 32.299 §7.2.229) or,
  without one, a configured margin (RFC 4006 §5.3: "well in advance"). The call goes on meanwhile,
  no longer than the time already granted.
- Re-INVITE and UPDATE (hold, codec change) may trigger an UPDATE by operator choice (table
  5.3.1.1). Not sent in the first version.
- CC-Time is in whole seconds. A part of a second at the end of the call is not counted: a 59.7 s
  call reports 59 (decision 10).
- The update at the answer reports 0 s without a Reporting-Reason. OPEN: none of its values fits.

### 3.3 The request (CCR, TS 32.299 §6.4.2)

| AVP (code) | Value |
|---|---|
| Session-Id, Origin-Host, Origin-Realm | One Session-Id per Ro session |
| Destination-Realm, Destination-Host | From config. Destination-Host is optional: without a configured host the first request names only the realm, later ones the OCS that answered |
| Auth-Application-Id (258) | 4 |
| Service-Context-Id (461) | §3.1 |
| CC-Request-Type (416), CC-Request-Number (415) | §3.2; the number counts from 0 |
| Event-Timestamp (55) | Time of the event |
| Subscription-Id (443) | The served user (P-Served-User, TS 32.260 §5.1.6): END_USER_E164 (0), digits without `+`, when the number is known; END_USER_SIP_URI (2) |
| Multiple-Services-Indicator (455) | MULTIPLE_SERVICES_SUPPORTED (1) |
| Multiple-Services-Credit-Control (456) | Requested-Service-Unit (437) and Used-Service-Unit (446), each with CC-Time (420); Reporting-Reason (872) whenever usage is reported (TS 32.299 §7.2.175); Rating-Group (432) and Service-Identifier (439) when configured |
| Termination-Cause (295) | In TERMINATION only |
| User-Equipment-Info (458) | Type IMEISV (0), decimal digits, 15 when only the IMEI is known (TS 32.299 §7.1.17), and only when the TAS knows it. Never MAC: that was Kamailio #3807 |
| Service-Information (873) | §3.4 |

Units go only inside Multiple-Services-Credit-Control: at the top level they are "not used in 3GPP"
(table 6.4.2.1). Subscription-Id is not repeated in Service-Information (Rf only, §7.2.192).

### 3.4 Service-Information (TS 32.260 §6.3.1.2, §6.3.3; vendor 10415)

IMS-Information (876):

| AVP (code) | Value |
|---|---|
| Event-Type (823): SIP-Method (824) | `INVITE`, `BYE`… |
| Node-Functionality (862) | AS (6) |
| Role-Of-Node (829) | ORIGINATING_ROLE (0); FORWARDING_ROLE (2) for a forwarding user |
| User-Session-Id (830), Outgoing-Session-Id (2320) | Call-ID of the incoming and the outgoing side |
| Calling-Party-Address (831) | P-Asserted-Identity, each value |
| Called-Party-Address (832) | Request-URI, SIP or tel URI |
| Requested-Party-Address (1251) | The number first dialled, only when different |
| Called-Asserted-Identity (1250) | P-Asserted-Identity of the 200 OK, in UPDATE |
| Time-Stamps (833) | SIP-Request-Timestamp (834), SIP-Response-Timestamp (835) |
| IMS-Charging-Identifier (841) | `icid-value` of P-Charging-Vector |
| Inter-Operator-Identifier (838) | Originating-IOI (839), Terminating-IOI (840), when present |
| Access-Network-Information (1263) | P-Access-Network-Info, when present |
| From-Address (2708) | The From header |
| Cause-Code (861) | TERMINATION only: 0 normal end, the SIP code of a failed call, 2 setup not completed, 3 internal error (TS 32.299 §7.2.35) |
| Reason-Header (3401) | TERMINATION only, when present |

MMTel-Information (2030), forwarding only: Supplementary-Service (2048) with MMTel-SService-Type
(2031) = 6 (CDIV); Service-Mode (2032) from the cause value of the last diversion: 0 CFU, 1 CFB, 2
no reply, 3 CFNL, 5 CFNRc; Number-Of-Diversions (2034); Associated-Party-Address (2035), the
forwarding user (TS 32.275 §6.3.1.2, TS 32.299 §7.2.193).

### 3.5 The answer

| Answer | What the TAS does |
|---|---|
| 2001 with Granted-Service-Unit (431) CC-Time | The call goes on for that long |
| 2001 with no time, or 0 | The call is refused or ended at once (TS 32.299 §6.5.3: with a zero quota the termination action is "enforced at the reception of the CCA message") |
| 2001 with units other than time | An incorrect answer: the call ends, TERMINATION with DIAMETER_BAD_ANSWER (RFC 4006 §8.17) |
| 4011 CREDIT_CONTROL_NOT_APPLICABLE | The call goes on with no further charging (RFC 4006 §9.1) |
| Any other failure, for the message or its one service | The call is refused or ended (TS 32.260 §5.3.2.3.1) |
| Final-Unit-Indication (430) | The call ends when the time is used up, then TERMINATION (RFC 4006 §5.6.1). REDIRECT and RESTRICT_ACCESS are handled as TERMINATE, as §5.6.1 allows |
| Validity-Time (448) | UPDATE when it runs out |
| No answer within Tx, 3002 or 3004 | Credit-Control-Failure-Handling (427), below |

`failure_handling` uses the names of RFC 4006 §8.14; the OCS's own value replaces it for that
session (§5.7):
- `terminate`: refuse or end the call (the RFC's default, and ours).
- `continue`: let the call go on without charging.
- `retry_and_terminate`: try another OCS if there is one, then as `terminate`. The RFC lets the call
  go on while the late answer is awaited.

It applies to postpaid users too: when the OCS does not answer, the TAS cannot know who they are.
Tx: RFC 4006 §13 recommends 10 s.

From the OCS: ASR (abort) → ASA, end the call, TERMINATION (TS 32.299 §6.5.5). RAR → RAA 2002 and an
UPDATE at once, or 2001 when one is already on its way (RFC 4006 §5.5).

### 3.6 What the user sees

- The caller is refused with **403**: TS 32.260 §5.3.2.3.2 A) describes a code for "understood the
  request but is refusing to fulfil it … should not be repeated", which is RFC 3261 §21.4.4.
  With `charging.refusal_code: 603` the caller gets the code of a barred outgoing call instead.
  Lab, 2026-12-23: after each of three 403s the iPhone tried CS fallback in the same second (MME log:
  MO-CSFB Extended Service Request, Service Reject #18) and left LTE (SOS) for about 25 s. After a
  603 (outgoing barring) it did not. TS 24.229 describes such a retry only for a certain 500 (§L.5).
- Only the charged party should learn that credit is the reason (same clause). When a forwarding
  user has no credit, the caller gets **480**, which does not say so (decision 12; the clause names no
  code).
- A `Reason` in the BYE is optional and must be configurable (same clause, B). Not built: none is sent.

## 4. Steps

One commit or more each, with tests, on branch `dev`.

1. This plan, the pinned documents, the roadmap.
2. **Done 2026-12-23.** `internal/ro` and what `internal/diameter` needs: application 4 is an IETF application, so in the
   capabilities exchange it goes in a plain Auth-Application-Id, not in
   Vendor-Specific-Application-Id as our peer code sends every application when a vendor is set;
   requests from the OCS (ASR, RAR). Fuzz test for the answer parser. A stand-in OCS for tests.
3. **Built 2026-12-23; lab-tested the same day. Always and busy forwarding were left for step 7 (operator).** `internal/b2bua` for charged calls, no charging yet (module `charging`,
   `roles/tas/charging.go`; `charging.enabled`; iFC in `docs/ifc.md`). To add for an AS: passing a Contact through
   when its feature tags ask for it, such as `isfocus` (TS 24.229 §5.7.5.1), and keeping the rest of
   the Route (§5.7.5.2.1). `internal/sip`, `txn` and `transport` brought in line with
   vectorcore-IMS. Lab test: hold, call waiting, conference merge, forwarding, voicemail.
   **The biggest risk of the plan.**
4. **Built 2026-12-23; the first charged call in the lab was right the same day (step 7).** The charging module (`roles/tas/charging.go`), config, one clean-up path for every way a call ends. A forwarded call is told
   by `orig-cdiv` in P-Served-User (no `sescase`; seen in the lab), and the log must say so. Calls to
   the voicemail address (`mmtel.voicemail.uri`) that were forwarded there are left out (decision 11).
5. **Loaded 2026-12-23.** CGRateS in the lab (§5).
6. **Built 2026-12-23.** API, web page (charged calls, OCS state, counters), manual section, and the
   CGRateS example in `docs/cgrates/`, run against the lab's CGRateS version on a development machine.
7. Lab tests: normal call, no credit, credit ends during the call, a long call with renewals, OCS
   down, forwarded call, conference, TAS restart during a call.
   - Done 2026-12-23: normal call from the prepaid user with two renewals, 141 s. The TAS log, the
     Ro capture (0 + 50 + 50 + 41 s), the balance ($0.141 less) and the call record agree.
   - Done 2026-12-23: postpaid caller (21 s); caller hangs up while it rings ($0); credit for two
     minutes (last grant 20 s, final; ended by the TAS at 120 s); no credit (4012, refused, the called
     phone does not ring); postpaid below zero (173 s, goes on). Balances and records right.
   - Done 2026-12-23: no credit with `refusal_code: 603`: the iPhone ends the call and stays on LTE.
   - Done 2026-12-23: always and busy forwarding to an outside number: two sessions, the caller for
     the call and the forwarding user (`17.32275`) for the forwarded part. The busy one charged
     right (14 s each); the first one twice, by CGRateS (§5, `channel_sync_interval`): repeat.
     A second call refused by the phone (call waiting off, 486) and forwarded: 34 s, 27 s and 27 s,
     each charged right to the payer, log, CDR and balance agree.
   - Done 2026-12-23: always forwarding, the forwarding user without credit: 4012, the outside number
     is not called, the caller gets 480, nobody is charged. The calling iPhone stays on LTE (MME log).
   - Done 2026-12-23: always forwarding, 370 s across the 5-minute mark with `channel_sync_interval`
     0: 9 grants each, $0.37 for the caller and $0.37 for the forwarding user, no 5012.
   - Done 2026-12-23: conference: 2860 calls 2832, 2832 calls 2834 and merges. The two calls are
     charged to who made them until the merge (24 s, 3 s), then 2832 for both parties (128 s each).
     On the merge the phone's BYE crossed ours and got 405; now 481 (RFC 3261 §15.1.2).
   - 2026-12-23, no-reply forwarding, first try: not forwarded. The called iPhone sent 200 itself 14 s
     after its 180, before the TAS's 20 s timer (its voice bearer came up at the same moment, MME
     log); the caller heard a voicemail greeting. It was the iPhone's
     Live Voicemail: with it off the call was forwarded after 20 s and charged right (37 s, $0.037
     for each payer, from the answer, not the ringing).
   - Done 2026-12-23: a caller with no account: refused. OCS stopped during a call: the TAS ends the
     call at the next request; new calls are refused; after the OCS's start calls work again. The OCS
     lost that call: the 60 s it had last reserved stay debited and there is no CDR.
   - Done 2026-12-23: TAS restarted during a call: both sides get BYE, and the final request is sent
     before the TAS stops (38 s, $0.038, CDR right). New calls work after the start.
8. Later: the warning before the credit runs out (Announcement-Information, TS 32.281).

## 5. CGRateS in the lab

A 0.11 development build, reached through the DRA, which chooses it by realm and application 4: the
TAS needs no OCS host in its configuration. Its Ro rules for voice were from Kamailio. A corrected
copy for the operator to load was made on 2026-12-23 and run against the same CGRateS version on a
development machine, with the TAS's Ro client, and loaded in the lab the same day.

What was changed (voice rules only; those for data and SMS are the same):
- Numbers with `+`; a called number rule that cannot match a port.
- 4012 inside Multiple-Services-Credit-Control for a grant of 0 seconds; 5030 only for an unknown
  user, 5031 for a number without a rate, 5012 for the rest; Final-Unit-Indication with a last,
  shorter grant.
- The call record at the end of the call, not the start.
- A session without news for 10 minutes is closed; the time last granted is then charged.
- The rules serve `32275@3gpp.org` (forwarding) too.
- A rate for `1…` numbers, and test accounts with money.

What was found:
- CGRateS's `*postpaid` mode does not add up the time of several requests: a call is recorded with
  0 seconds. Postpaid users are therefore accounts that may go below zero (`AllowNegative`).
- Its Abort-Session-Request goes out with the command code of a Credit-Control-Request (272, not
  274), also in newer versions, so CGRateS cannot end a call at once. Credit that runs out does end
  it, with the next answer. No session connection for ASR was therefore set up.
- **`sessions.channel_sync_interval` must be 0.** Every so often (5 min in the lab) CGRateS asks its
  clients for their open calls and closes the sessions they do not name. Its Diameter agent has no
  such query (`V1GetActiveSessionIDs` is not implemented), so every Diameter session open then is
  closed and recorded with the time last granted; the call's next request opens a second one. Lab,
  2026-12-23: a forwarded call of 41 s was charged 60 s and again 41 s for both payers, and the last
  request got 5012. The same with a local CGRateS and 3 s; right with 0. Lost calls are still closed
  by the 10 minute limit in our rules. Set to 0 in the lab 2026-12-23.
- After 5030 or 5031 CGRateS keeps the session open until the 10 minutes are over. No money is held.
- The answer time in its call records is the time of the INVITE; the duration is right.

## 6. Rules

- Lab OCS and test accounts only; no real billing.
- Emergency calls are never charged and never wait for charging.

## 7. Open questions

None at present.
