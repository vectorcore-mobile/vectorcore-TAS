# iFCs for the TAS modules

How the HSS sends requests to each TAS module. Each module has its own iFC, and each iFC
names its own `ServerName` with a `module` URI parameter (operator decision 2026-12-10,
`docs/plans/m0-m1.md` §0). The S-CSCF puts that URI on top of Route and adds `;lr`
(TS 24.229 §5.4.3.2 step 5 a)); the TAS picks the module from it.

The XML form is TS 29.228 Annex B (as the vectorcore-IMS S-CSCF reads it,
`roles/scscf/ifc.go`). Addresses below are examples (RFC 5737).

## USSD codes

Codes such as `*135#`, which the phone sends as USSD over IMS (TS 24.390 V17.0.0): the TAS answers with a text.

```xml
<InitialFilterCriteria>
  <Priority>4</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
    <SPT><Group>0</Group>
      <SIPHeader><Header>Recv-Info</Header><Content>g.3gpp.ussd</Content></SIPHeader>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=ussd</ServerName>
    <DefaultHandling>1</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
```

- `Recv-Info: g.3gpp.ussd` is in every USSD request (TS 24.390 §4.5.4.1 item 2). No quotes in `Content`: they would have to be in the
  header field too (TS 29.228 Annex F). An ordinary call with that header field is passed on unchanged.
- Priority: before all other modules. After the charging module a code would be charged, or refused, as a call; after announcements
  a refused code would get a message.
- `DefaultHandling` 1 (SESSION_TERMINATED): when the TAS is down or the module is off, the phone gets an error. With 0 the code
  would go on as a call to the core's default route.
- `ussd.enabled: true` in the TAS configuration, and `enabled: true` on the code.
- For a text with `{balance}`: `charging.enabled: true` and an OCS that sends the amount ([CGRateS](cgrates/README.md)). The user does
  not need the charging iFC for it, only an account.
- An iFC that sends the same requests to another USSD server must go.

## Announcements

Every new call of our users (`docs/plans/m5-announcements.md`): when it fails, the caller hears why
before the error.

```xml
<InitialFilterCriteria>
  <Priority>5</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=announcements</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
```

- Priority: before every other module (here local numbering has 10). The module then sees every
  failure behind it: of the called side, of the core, of barring and of charging.
- Only `SessionCase` 0, ORIGINATING_REGISTERED: the caller's side plays. Other calls sent to the
  module pass as through a proxy.
- The S-CSCF must send P-Served-User with `sescase=orig` (vectorcore-IMS `isc.served_user_params`).
- `announcements.enabled: true` in the TAS configuration; off, the request gets 503 and the call
  goes on without the module (`DefaultHandling` 0).

## Local numbering

Originating requests whose Request-URI is a tel URI holding a number in non-international
format with a `phone-context`, which is how our phones send a national number
(`testdata/pcaps/README.md`). For a tel URI, a `RequestURI` SPT is matched against the
telephone-subscriber part (TS 29.228 Annex F), so `^[^+][^;]*;phone-context=` matches
`5551234;phone-context=…` and not `+15551234` or a SIP URI's host.

```xml
<InitialFilterCriteria>
  <Priority>10</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><RequestURI>^[^+][^;]*;phone-context=</RequestURI></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=numbering</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
```

- `SessionCase` 0 is ORIGINATING_REGISTERED (TS 29.228 Annex B). Unregistered users are not
  served by vectorcore-IMS yet.
- `DefaultHandling` 0 is SESSION_CONTINUED: if the TAS does not answer, the call goes on
  without translation (roadmap §1). The S-CSCF then handles the local number itself
  (TS 24.229 §5.4.3.2 step 10: its default route, or an error).
- With `ConditionTypeCNF` 0 (DNF) the SPTs of one group are ANDed and the groups ORed
  (TS 29.228 Annex C). To translate MESSAGE (SMS over IP) too, repeat the three SPTs as
  group 1 with `<Method>MESSAGE</Method>`.
- Priority (a smaller value is checked first, TS 29.228 Annex B.2.2): after any iFC for codes
  that change a service, which take those requests first, so they never reach this module
  (TS 24.229 §5.7.1.7.1 NOTE 2); before every other originating service, so that those see
  an E.164 number (roadmap §1).
- Module requests are accepted only from the addresses in `ims.trusted` of the TAS
  configuration (the S-CSCFs).
- A request for a module that is switched off gets 503, which makes the S-CSCF apply
  DefaultHandling.

## MMTel (call forwarding)

Terminating INVITEs to the served user (TS 24.604 §4.3.3: "Based on the Initial Filter
Criteria (IFC) Rules, indicating that the served user is subscribed to the CDIV supplementary
services, the communication is forwarded to an AS"; the TS 24.604 Annex B example).

```xml
<InitialFilterCriteria>
  <Priority>20</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>1</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
    <SPT><Group>1</Group><SessionCase>2</SessionCase></SPT>
    <SPT><Group>1</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=mmtel</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
```

- Group 0 is `SessionCase` 1, TERMINATING_REGISTERED; group 1 is `SessionCase` 2,
  TERMINATING_UNREGISTERED, which forwarding when not logged in (CFNL) needs. With
  `ConditionTypeCNF` 0 the groups are ORed (TS 29.228 Annex C). There is no
  `ProfilePartIndicator`, so the iFC belongs to both the registered and the unregistered part
  of the profile (TS 29.228 Annex B); with one, it would have to be absent or 1 (UNREGISTERED)
  for group 1 to be used. The S-CSCF runs unregistered filters since vectorcore-IMS 5b3975d.
- For an unregistered user only CFNL applies: "The UE being not reachable does not include
  being not registered" (TS 24.604 §4.9.1.3 not-reachable NOTE 2).
- No iFC with `SessionCase` 4 (ORIGINATING_CDIV) for this module: the forwarded request
  needs nothing more from it. Such a filter is for the forwarding user's originating services
  (barring, charging), which the S-CSCF runs since vectorcore-IMS 5b3975d with P-Served-User
  `;orig-cdiv`; this module passes those requests on unchanged.
- The TAS tells the session case from P-Served-User `sescase=term` (RFC 5502): the S-CSCF must
  send it (vectorcore-IMS `isc.served_user_params`). Without it the request is passed on
  unchanged.
- `DefaultHandling` 0 (SESSION_CONTINUED): if the TAS does not answer, or the module is off
  (503), the call goes on without forwarding.
- The users' settings are simservs documents (TS 24.623), set with
  `PUT /api/v1/simservs/{user}` until the phones' XCAP is built (M2.2).
- Voicemail defaults (`mmtel.voicemail`) need no other iFC: they are rules of this module.

## MMTel (outgoing barring)

Originating INVITEs of the served user, for outgoing communication barring (TS 24.611 V17.0.0
§4.5.2.4.1). The same module as above, so the same `ServerName`; without this iFC outgoing barring
does nothing to the user's own calls (it still applies to the target of their forwarding).

```xml
<InitialFilterCriteria>
  <Priority>12</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=mmtel</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
```

- Priority: after local numbering (10), so that barring sees the number as `+…`; each iFC needs its
  own priority.
- The TAS tells an outgoing call from P-Served-User `sescase=orig` (RFC 5502).
- `DefaultHandling` 0 (SESSION_CONTINUED): if the TAS does not answer, the call goes on, barred or
  not. 1 (SESSION_TERMINATED) would stop **every** outgoing call of the user while the TAS is
  down.
- Emergency calls the P-CSCF recognises go to the E-CSCF and never reach this filter
  (TS 24.229 §5.2.10.4). For any that do, `mmtel.barring.emergency` lists what is never barred.
  The vectorcore-IMS S-CSCF takes no `urn:` Request-URI (416), so a service URN does not get this
  far today.

## Charging

The calls whose user pays (`docs/plans/m4-ro.md`). The TAS asks the OCS before the call goes on, and
stays in the call as a B2BUA until its end, so that it can end it.

```xml
<InitialFilterCriteria>
  <Priority>14</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
    <SPT><Group>1</Group><SessionCase>4</SessionCase></SPT>
    <SPT><Group>1</Group><Method>INVITE</Method></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.30:5060;module=charging</ServerName>
    <DefaultHandling>0</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
```

- Group 0 is `SessionCase` 0, ORIGINATING_REGISTERED: the caller pays. Group 1 is `SessionCase` 4,
  ORIGINATING_CDIV: the forwarding user pays for the forwarded part. Leave out the one not wanted.
- Priority: after local numbering (10) and outgoing barring (12), so that the number is `+…` and a
  barred call is never charged.
- `charging.enabled: true` in the TAS configuration; off, the request gets 503 and
  DefaultHandling applies.
- `DefaultHandling` 0 (SESSION_CONTINUED): when the TAS is down or the module is off, calls go on
  unpaid. 1 (SESSION_TERMINATED), right for prepaid users, stops them instead.
- The S-CSCF must send P-Served-User (vectorcore-IMS `isc.served_user_params`): `sescase=orig` or
  `orig-cdiv` tells who pays. A request without it, and any other session case, is not charged.
- Not charged either, and passed on as by a proxy: emergency calls, and calls forwarded to voicemail
  (unless `charging.charge_voicemail`).
- Refused by the OCS, or no answer from it with `failure_handling: terminate`: the caller gets 403
  (or 603, `charging.refusal_code`: use it without 2G/3G, or iPhones leave LTE for a while); a
  caller whose call was forwarded gets 480 when the forwarding user has no credit.
- An example OCS (CGRateS): [docs/cgrates](cgrates/README.md).
- A call to the TAS's own conference factory passes this module as a proxy: the parties are
  charged, not the conference itself.

## Listening to voicemail: to our voicemail server, not the TAS

Only for the voicemail server of this repository ([voicemail.md](voicemail.md)). A user's call to the voicemail address goes to
the server from the user's own S-CSCF, which adds P-Served-User (RFC 5502). By that the server knows the user's own phone, and
asks for no PIN.

```xml
<InitialFilterCriteria>
  <Priority>22</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>INVITE</Method></SPT>
    <SPT><Group>0</Group><RequestURI>^vm\.ims\.example\.net$</RequestURI></SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.40:5060</ServerName>
    <DefaultHandling>1</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
```

- After local numbering (10), which turns the short code (such as `*86`) into the voicemail address.
- **Charging:** with 22 the call passes the charging module (14) first and is charged like any call; `charging.charge_voicemail` is only
  about forwarded calls. With 13 it goes to the voicemail server before that module, and listening is free.
- **Calling the own number** (`mmtel.voicemail.own_number: true`) needs this iFC after the outgoing mmtel iFC (12), which changes the
  address; 13 and 22 both are.
- `SessionCase` 0 only: forwarded calls (4, ORIGINATING_CDIV) go to the voicemail address by DNS as before.
- The S-CSCF must send P-Served-User with its parameters (vectorcore-IMS `isc.served_user_params`). Without them the
  server answers 403, or asks for number and PIN when `access.other_phones` is on.
- The RequestURI pattern is for the host only: for a SIP URI it is matched against the hostport, never against `sip:` or the user part
  (TS 29.228 Annex F). With a port in the voicemail address, the pattern needs it too: `^vm\.ims\.example\.net:5060$`.
- 22, not 20: no two iFCs of a user may have the same priority (TS 29.228 Annex B), and call forwarding has 20.
- The S-CSCF matches the address after local numbering has changed it (vectorcore-IMS 3b0c191, `roles/scscf/routing.go` `returned`).
  Works in the lab (2026-12-25), with a user calling their own number.
- If the voicemail address is an IP address with a port, so is the pattern: `^192\.0\.2\.40:5060$`.
- If the server answers 403 "not the user's own phone", look whether the S-CSCF has this filter: its `/api/v1/registrations` lists
  each user's.

## Message waiting (MWI): to the voicemail server, not the TAS

The phone subscribes to the `message-summary` event package at one of its own public user
identities (TS 24.606 V17.0.0 §4.7.2.1, RFC 3842). An originating iFC sends that SUBSCRIBE to
the voicemail server, which keeps the subscription and sends the NOTIFYs (§4.7.2.5); the TAS
is not involved. The trigger is TS 24.606 Annex B (Method SUBSCRIBE, Event `message-summary`),
which the vectorcore-IMS S-CSCF matches as a SIPHeader SPT (`roles/scscf/ifc.go`).

```xml
<InitialFilterCriteria>
  <Priority>30</Priority>
  <TriggerPoint>
    <ConditionTypeCNF>0</ConditionTypeCNF>
    <SPT><Group>0</Group><SessionCase>0</SessionCase></SPT>
    <SPT><Group>0</Group><Method>SUBSCRIBE</Method></SPT>
    <SPT><Group>0</Group>
      <SIPHeader><Header>Event</Header><Content>^message-summary</Content></SIPHeader>
    </SPT>
  </TriggerPoint>
  <ApplicationServer>
    <ServerName>sip:192.0.2.40:5060</ServerName>
    <DefaultHandling>1</DefaultHandling>
  </ApplicationServer>
</InitialFilterCriteria>
```

- `192.0.2.40` stands for the voicemail server (RFC 5737 example address).
- Annex B also matches the Request-URI against the user's identity. That is left out here:
  `SessionCase` 0 already limits the filter to the user's own requests, and a Request-URI SPT
  would need one pattern per user.
- `DefaultHandling` is an open question (`docs/plans/m2-voicemail.md` Q7). 0
  (SESSION_CONTINUED) would send an unanswered SUBSCRIBE on to the user's own identity, that
  is, towards the phone itself; 1 (SESSION_TERMINATED) returns an error to the phone, which
  stops retrying until it registers again if the error is 489 or 405 (§4.7.2.1).
- The S-CSCF does not record-route a SUBSCRIBE (vectorcore-IMS `roles/scscf/routing.go`), so
  the NOTIFYs follow the P-CSCF's Record-Route straight to the phone.
