# Plan — MMTel service data in the HSS over Sh

Agreed with the operator on 2026-12-22. Replaces the SQLite store of M2.1 (`docs/roadmap.md` M2,
"Changed (2026-12-21)"). Clause numbers refer to the versions pinned in `docs/specs.md`
(TS 29.328 V17.5.0, TS 29.329 V17.0.0, TS 29.229 V17.3.0, TS 29.364 V17.0.0, TS 24.604 V17.0.0).

The HSS side is vectorcore-hss 1.6.0 (items SH-0 to SH-5 and HSS-29, merged to main
2026-12-22). The TAS is the first application server to use its Sh-Update, Sh-Subs-Notif and
Sh-Notif (operator, 2026-12-21): HSS problems found here are expected.

## 1. Operator decisions (2026-12-22)

| # | Question | Answer |
|---|---|---|
| 1 | SQLite | Removed: the store, its table, the `mmtel.store` setting and the `modernc.org/sqlite` dependency. The HSS is the only store |
| 1a | A user with no CDIV data in the HSS | Authorized; the TAS defaults (`mmtel.voicemail.defaults`) apply. Operator option `mmtel.cdiv.authorized_when_absent`, default true. `authorized="false"` means no CDIV |
| 1b | The operator part's per-user values against TAS config | The user's values win (total number of diversions, no-reply timer); `cdiv.max_diversions` and `cdiv.no_reply_timer` are the defaults |
| 2 | HSS unreachable during a call | A cached user gets the cached copy. An uncached user is handled as a user with no data (1a), logged and counted. The wait for the UDA is typed config, default 2 s (operator's choice, not from a spec) |
| 3 | The operator API's user list | Removed (Sh cannot list users). The web UI's call forwarding page gets a search box for one user |
| 4 | Documents in the SQLite file | Not copied; the HSS starts empty |
| 5 | Reaching the HSS | Config as in the IMS core: `local_realm`, `destination_realm`, a list of peers with failover. Lab: the DRA, which routes Sh (Application-Id 16777217) to the HSS; the TAS realm is `ims.<home network>`, listed in the HSS's `ShAuthorizedRealms`. A peer straight to the HSS is needed later (also for the IMS core); not built or tested now |
| 6 | Which HSS for development | The lab HSS, through the DRA (approved 2026-12-22) |
| 7 | Users with no data in the HSS | Not cached: every call asks the HSS (UDR), and the TAS subscribes once data appears. TS 29.328 §6.1.3.1 step 5: the HSS refuses a subscription to absent data (5106), so it could not tell the TAS when the data is created |
| 8 | Operator part the TAS writes for a user who has none | `<operator-communication-diversion authorized="true" xsi:nil="true"/>`: TS 29.364 §7.2.8.2.2 makes all five children required but the element `nillable`; no values invented, TAS config defaults apply (1b). Values the operator sets in the HSS are kept on every write. With `authorized_when_absent: false` the TAS refuses to save settings for a user with no operator part |
| 9 | Delete on the TAS's API and page | Removes only the user's CDIV settings: `<communication-diversion/>` stays, empty (valid, TS 24.604 §4.9.2), with the operator part. The repository data is removed only when it holds nothing but what the TAS wrote (the nil operator part of 8) |
| 10 | Other services in a simservs document | Refused with a clear error for now; each MMTel service maps to its own `complete-<service>` element and is added with the service (operator, 2026-12-22) |

## 2. What the specs say

- **Where the data lives:** TS 29.364 §5: with AS interoperability "the Service Data attached to
  a user shall be stored in the HSS". Service-Indication "MMTEL-Services" (§7.2.0).
- **The document:** one `<MMTelServices>` element (§7.2.1). Each service is a `complete-<service>`
  element holding the user part and the operator part; both are required inside it
  (`complete-communication-diversion-type`). The user part of CDIV is the TS 24.604 §4.9.2
  schema (§7.2.8.1).
- **The operator part of CDIV** (§7.2.8.2): required attribute `authorized`; CDIV "is authorized
  by the operator by setting the 'authorized' attribute … to 'true'" (§7.2.8.2.1). Children:
  `communication-retention-on-invocation`, `retention-when-diverting-rejected-at-diverted-to-user`,
  `total-number-of-diversions-for-each-communication`, `cdiv-indication-timer`,
  `communication-forwarding-on-no-reply-timer`. It has no forwarding rules: the voicemail
  defaults stay in TAS config.
- **Sh use** (§8.1): after a change the AS "shall update the Service Data in the HSS with the
  Sh-Update procedure"; after a download it "should subscribe" (Sh-Subs-Notif); then it shall
  support Sh-Notif; "HSS and AS shall use Sequence Number information to ensure data
  synchronization" (TS 29.328 §6.1.2.1: 0 on create, n+1, 65535 wraps to 1; 5105 when out of sync).
- **Diameter:** TS 29.329 §6.1 (UDR/UDA, PUR/PUA, SNR/SNA, PNR/PNA). Every request carries
  `Destination-Realm`. Notif-Eff is not used: one Service-Indication per request.

## 3. Steps

One commit each, with tests, on branch `dev` (steps 4 and 6 went in one commit).

1. This plan and the roadmap entry.
2. `internal/diameter` copied from vectorcore-IMS (peer, pool, transport, codec) with
   `ORIGIN.md`. A new `internal/sh`: the Sh commands and AVPs and the Sh-Data repository data,
   generic (no TAS references). Fuzz tests for the User-Data parser; the Sh-Data XSD
   (`ShDataType_Rel17.xsd`, TS 29.328) in `internal/sh/testdata/` to check what the TAS writes.
3. The Sh client in `internal/sh`: UDR (Data-Reference 0 + Service-Indication), PUR with
   Sequence-Number, SNR subscribe and unsubscribe, a PNR handler. Errors 5105, 5008, 4101,
   5102–5104 reported clearly.
4. `roles/tas/store` on Sh only; SQLite removed. The ETag is the Sequence-Number, so `If-Match`
   keeps working; 5105 becomes a precondition failure.
5. Translation in `roles/tas/simservs`: simservs document ↔ `MMTelServices`, CDIV only (the one
   service built). Other `complete-*` elements are kept as they are on write. Decisions 1a and 1b.
6. Cache and subscription: UDR + SNR on first use, PNR replaces the cached copy. The SNR asks
   for no Expiry-Time (TS 29.328 §6.1.3.1 step 4: unlimited); if the HSS sets one, the copy is
   dropped when it passes and the next use reads and subscribes again. Calls read the cache.
   Decisions 2 and 7.
7. API and web UI: the user list removed, the search box added (decision 3).
8. Lab test against the lab HSS: realm check, read, write, 5105 on a stale write, Sh-Notif after
   a change in the HSS UI.

**Lab result (operator, 2026-12-22): all steps pass.** TAS `dev` through the DRA (SCTP) to the
lab HSS, realm `ims.<home network>`:
- CFU saved in the web UI, stored in the HSS, and a call from a second UE and one from outside
  the IMS forwarded; forward removed, the call reached the user;
- a change made in the HSS UI used on the next call without a restart (Sh-Notif);
- a stale save from a second browser tab refused (5105 → 412);
- Remove settings deleted the record (only what the TAS wrote was in it).

Found on the way: the realm was put in the HSS's `SLhAuthorizedRealms` instead of
`ShAuthorizedRealms` (5102; config, not a bug); new data carried an XML declaration that the Sh
client refused (3572d10); namespace declarations repeated in the stored document (676696d,
8bce551).

## 4. Open

- OPEN: TS 29.364 §7.2.8.2 — `cdiv-indication-timer` and the two retention options are not used
  by the TAS yet; what the TAS does with them is decided when the behaviour they control is built.
- OPEN: a peer straight to the HSS (decision 5). By reading the vectorcore-IMS code it should need
  only config (the CER check accepts a peer that has the Sh application, or a relay); to be
  confirmed in a lab test.
