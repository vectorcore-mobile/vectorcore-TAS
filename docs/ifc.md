# iFCs for the TAS modules

How the HSS sends requests to each TAS module. Each module has its own iFC, and each iFC
names its own `ServerName` with a `module` URI parameter (operator decision 2026-12-10,
`docs/plans/m0-m1.md` §0). The S-CSCF puts that URI on top of Route and adds `;lr`
(TS 24.229 §5.4.3.2 step 5 a)); the TAS picks the module from it.

The XML form is TS 29.228 Annex B (as the vectorcore-IMS S-CSCF reads it,
`roles/scscf/ifc.go`). Addresses below are examples (RFC 5737).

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
