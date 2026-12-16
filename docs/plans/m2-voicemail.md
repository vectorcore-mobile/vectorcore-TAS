# Plan — voicemail and message waiting (before M2.2)

Draft of 2026-12-15, for the operator's go-ahead. No code is written until then (HANDOFF §8).
Clause numbers refer to the versions pinned in `docs/specs.md` (TS 24.606 V17.0.0, TS 24.604
V17.0.0, GSMA IR.92 17.0; RFC 3842, RFC 4458).

## 1. Operator decisions (2026-12-15)

| # | Question | Answer |
|---|---|---|
| 1 | Voicemail server | Start with an outside server (Asterisk, FreeSWITCH or similar). A voicemail module in the TAS stays a valid later option |
| 2 | How a user reaches their own mailbox | Operator setting: a short code (e.g. `*86`), the user's own number, or both |
| 3 | Forwarding to voicemail in each user's starting settings | Yes, as an operator setting |
| 4 | MWI (message waiting indication) | Yes, if the phones support it |
| 5 | Order | Before M2.2 (Ut/XCAP) |
| 6 | Template scope (Q4, 2026-12-16) | Voicemail is expected by default for every user; "users' settings are priority but defaults to voicemail". Go-ahead for T1, T2, T3, T6 the same day |
| 7 | Voicemail server (2026-12-16) | Not chosen (Asterisk or FreeSWITCH). The TAS is built for other operators too: what differs between voicemail servers is an operator option, not a choice for our lab |

## 2. What the specs say

### 2.1 No voicemail service in 3GPP MMTel

- TS 24.173 and GSMA IR.92 define no "voicemail" supplementary service. A voicemail system is a
  diversion target: TS 24.604 §4.5.2.6.1 names it as "a non-retargeting destination (e.g.
  Voicemail)". IR.92 §2.2.3.1 uses `sip:voicemail@example.com` as an example public identity.
- How a subscriber reaches and manages the mailbox is out of scope (TS 24.606 §4.2.1 NOTE).

### 2.2 Depositing a message (call forwarding to voicemail)

- RFC 4458 §2: the Request-URI names the voicemail service; the `cause` parameter gives the
  reason (302 unconditional, 486 busy, 408 no reply, 503 not reachable, 404 unknown);
  the optional `target` parameter names the mailbox,
  e.g. `sip:voicemail@example.com;target=bob%40example.com;cause=486`.
- M2.1 already sends `cause=` and History-Info (TS 24.604 §4.5.2.6.2.2), whose entries name the
  diverting user. It does not send `target=`.
- TS 24.606 §4.4.3.1: whether a mailbox serves one public identity, a group or all of a
  subscriber's identities is operator policy.
- **Diversion limit:** TS 24.604 §4.5.2.6.1 — if the limit is exceeded and the diverted-to
  destination "is known to be a non-retargeting destination (e.g. Voicemail), then it is based
  on operator policy to allow the communication diversion to be executed". Today the TAS rejects
  (M2.1 "Not done" list).

### 2.3 Message waiting indication (TS 24.606, RFC 3842)

- **Phones:** IR.92 §2.3.5 — "The UE must and the IMS core network can support" MWI (TS 24.606,
  RFC 3842). Table 2.1 lists MWI among the services of §2.3.1.
- **The phone** (§4.7.2.1) sends a SUBSCRIBE for `message-summary` (RFC 6665, RFC 3842)
  addressed to one of the subscriber's own public user identities. On 489 or 405 it does not
  retry until it deregisters.
- **Routing to the MWI server:** §4.5.2 NOTE and Annex B — an originating iFC with
  Method = SUBSCRIBE and SIPHeader Event = `message-summary` (Annex B also matches the
  Request-URI) names the MWI server as the AS. No PSI is needed.
- **The MWI server** (§4.3.2, §4.7.2.5) acts as a terminating UA (TS 24.229 §5.7.2): it
  identifies the account (§4.4.3.2: any of the subscriber's identities), checks the
  subscriber's identity (§5.7.1.4) and authorisation (§5.7.1.5), answers, and sends NOTIFYs
  with `application/simple-message-summary` (RFC 3842 §5; TS 24.606 §4.6 tables 1, 2).
- **Activation and deactivation:** MWI is active once the SUBSCRIBE succeeds and ends when the
  subscription expires or a NOTIFY fails (§4.7.1). CDIV does not affect MWI (§4.9.7).

## 3. What the core already provides (vectorcore-IMS, checked 2026-12-15)

- **PSI subdomains** (`a05f192`, 2026-12-13; TS 24.229 §5.3.2.1 step 3, TS 23.228
  §5.4.12.3 b)): a Request-URI whose domain is in the I-CSCF's `ims.psi_subdomains` skips the
  HSS. The I-CSCF resolves it with its DNS server (RFC 3263) and sends it straight to the
  server, Request-URI unchanged. Our own users' requests reach the I-CSCF when the subdomain is
  in the S-CSCF's `home_domains` (`config/icscf.example.yaml`).
- **iFC SIPHeader triggers** (`roles/scscf/ifc.go`, TS 29.228 Annex F): an Event header trigger
  can match `message-summary`.
- **SUBSCRIBE to an AS** (`roles/scscf/as.go`, `routing.go`): sent by iFC; the S-CSCF does not
  record-route a SUBSCRIBE (an OPEN there, NOTE 19). NOTIFYs from the MWI server then follow the
  route set from the P-CSCF's Record-Route, not through the S-CSCF.
- **AS-originated requests** (`dc65001`, `c69d0ae`): not needed for this plan.

So no new core code is expected: only configuration (a subdomain, DNS, an iFC).

## 4. Proposed design

### 4.1 Lab setup (no TAS code)

1. **Voicemail server:** Asterisk (already in the lab) with voicemail and MWI, reachable from
   the I-CSCF and the S-CSCF.
2. **Address:** `sip:voicemail@vm.<home domain>`. Add `vm.<home domain>` to the I-CSCF's
   `ims.psi_subdomains` and to the S-CSCF's `home_domains`; lab DNS points it at the voicemail
   server.
3. **MWI iFC** per user (TS 24.606 Annex B): SessionCase 0 (originating), Method SUBSCRIBE,
   SIPHeader Event `message-summary`, AS = the voicemail server; DefaultHandling: Q7.
   Added to `docs/ifc.md`.

### 4.2 TAS changes

| # | Change | Source |
|---|---|---|
| T1 | Config `mmtel.voicemail.uri` (the voicemail service address); empty = feature off | RFC 4458 §2 |
| T2 | Voicemail by default for every user (decision 6): the operator's voicemail rules (busy, no-answer, not-reachable, not-registered; set in config) apply for each condition the user's own settings have no rule for. Applied when the call is handled, not written into the stored document, so the user's own rules always win and a change of the voicemail address reaches everyone. A user who switched forwarding off (`active=false`) or has a rule for that condition (even a deactivated one) gets no default for it | Operator decisions 3, 6; IR.92 §2.3.2 (the phone changes only rules that exist: M2.2 serves the defaults in its document) |
| T3 | Diversion limit: operator option `mmtel.voicemail.over_limit` (allow or reject) when the target is the voicemail address | TS 24.604 §4.5.2.6.1 |
| T4 | Mailbox access: numbering rules for the short code and for "own number" (Request-URI = caller's own number on the originating side), both mapping to the voicemail address. Each switched by config | Operator decision 2; TS 24.229 §5.7.1.7; RFC 4458 §2.3 |
| T5 | `mmtel.voicemail.target`: none, number or uri. Built 2026-12-16 as an option (decision 7) | RFC 4458 §2.1, §5 |
| T6 | Web UI and API: show the voicemail address, the template, and "Try a call" results for voicemail rules | — |

T2 is a stop-gap: M2.2 serves the same template as the phone's starting XCAP document.

### 4.3 Not in this step

- A voicemail module inside the TAS (media, prompts, recording): later, if wanted; it needs the
  media decision (MRF or media in the TAS) shared with conferences and announcements.
- MWI notifications from the TAS: the voicemail server sends them.

## 5. Questions (OPEN)

1. **Do our phones send the MWI SUBSCRIBE?** IR.92 says they must; no capture shows it yet
   (the P-CSCF logs in vectorcore-IMS `temp/pcscf-testing` show none, but no server was there to
   answer). Lab: capture a registration with the iFC in place and look for
   `SUBSCRIBE … Event: message-summary`. Store the capture in `testdata/pcaps/` (anonymised).
2. **`target=` (T5):** answered 2026-12-16 from Asterisk's source (`res/res_pjsip_diversion.c`,
   master): with no Diversion header it reads History-Info (since commit 888090ab18, 2020-08):
   the entry with `index=1` is the redirecting-from party, the last entry the redirecting-to,
   and the `cause` of the last entry's URI the reason (486 user-busy, 408 no-answer, 503
   unavailable, 302 unconditional, 404 unknown). The dial plan sees `${REDIRECTING(from-num)}`
   and `${REDIRECTING(reason)}`. `target=` is not read. FreeSWITCH (`mod_sofia/sofia.c`,
   master) parses neither: History-Info is one raw variable (`sip_history_info`), the
   Request-URI parameters another (`sip_req_params`); its dial plan extracts the mailbox,
   which `target=` makes simpler. So T5 is built as an option (decision 7). Lab checks: the Asterisk
   version (a crash on a tel URI in History-Info was fixed in 51e2187a14, 2020-12; our first
   entry can be a tel URI) and mailbox names matching `from-num` (e.g. `+15551234567`).
3. **"Own number" access (T4):** a call to one's own number normally reaches the terminating
   side. Doing it on the originating side means the numbering module recognises
   "Request-URI = served user". Check against TS 24.229 §5.7.1.7 before building; the short
   code alone may be enough.
4. **Template scope (T2):** answered 2026-12-16 — every user (decision 6). How it applies to
   users with settings of their own: §4.2 T2 proposal, awaiting confirmation.
5. **Do Not Disturb on the iPhone:** its log shows `sendToVoicemail … reason: DoNotDisturb`
   (vectorcore-IMS `temp/pcscf-testing/IPHONE_IMS_DEBUG/console-inbound-IMS.txt`). Which
   response the phone sends decides whether CFB covers it. Check in the lab capture.
6. **One mailbox per identity or per subscriber** (TS 24.606 §4.4.3.1): a voicemail-server
   setting; the TAS sends the served identity either way.
7. **DefaultHandling of the MWI iFC:** with SESSION_CONTINUED, a SUBSCRIBE the voicemail server
   does not answer goes on to the user's own identity (the terminating side, the phone itself).
   SESSION_TERMINATED returns an error to the phone instead. TS 24.606 gives no choice; to
   decide.

## 6. As built (2026-12-16): T1, T2, T3, T5, T6

- **Config** `mmtel.voicemail` (`roles/tas/cdiv` `VoicemailConfig`): `uri` (SIP or tel; empty:
  off), `defaults` (any of busy, no-answer, not-reachable, not-registered), `over_limit`
  (reject or allow; required with a `uri`), `target` (none, number, uri). Checked at start and on each save.
- **Defaults** (`simservs.CDIV.WithDefaults`, used by `effectiveCDIV` in `roles/tas/mmtel.go`):
  for each default condition no rule of the user has (active or deactivated), a rule with that
  one condition forwarding to `uri` is added after the user's rules, with the forward-to
  schema defaults (TS 24.604 §4.9.2: notify-caller true). Built when the call arrives; nothing
  is stored. A user with forwarding switched off (`active="false"`) gets none. A user whose
  document cannot be read gets the defaults (logged). PSAP callbacks are still never forwarded.
- **Limit** (§4.5.2.6.1): with `over_limit: allow`, a diversion whose Request-URI equals `uri`
  (RFC 3261 §19.1.4 comparison, so `cause=` does not matter) is made past `max_diversions`.
  Any other target still gets 480/486.
- **Log:** `cdiv: diverted` has `operator_default=true` for a default rule; `cdiv: diversion
  limit reached; allowed to voicemail` for T3.
- **API and UI:** `/api/v1/status` `mmtel.voicemail` and `mmtel.voicemail_defaults`; the trial
  (`POST /api/v1/simservs/{user}/try`) says `default: true` when the rule is an operator
  default, and works for a user with no settings. The Call forwarding page names the voicemail
  address and the default conditions. The Settings page shows the new section from the schema.
- **Target** (T5, `mmtel.voicemail.target`): with number or uri, a request whose Request-URI is
  the voicemail address gets `target=<mailbox>`, escaped (RFC 4458 §5, RFC 3261 §25.1 pvalue):
  number is the served user's telephone number (`+15550100`), uri their identity as the
  settings are keyed (`tel:+15550100`, or `sip:alice%40ims.example.net`); number falls back to
  uri for a user without a number. History-Info's last entry carries the same URI.
- **Not built:** T4 (own-number access) waits for the lab capture; `*86` is a numbering rule
  in config.
- **Rule ids** of defaults are `operator-default-<condition>`. Ids only name the rule in logs
  and the trial; a user rule with the same id changes nothing in the selection.

