# Specifications

3GPP release: **Rel-17**, as in vectorcore-IMS. Clause numbers in comments refer to the
versions below. Pin a document here before writing code that cites it: a 3GPP
document at the newest Rel-17 version in the 3GPP archive; a GSMA document at the GSMA version
number (GSMA versions are not tied to 3GPP releases) whose 3GPP references match Rel-17.

| Document | Version | Used for |
|---|---|---|
| TS 24.229 | V17.19.0 | §5.7 AS procedures, §5.7.1.7 local numbering, ISC from the S-CSCF side (§5.4.3) |
| TS 23.228 | V17.3.0 | §4.2.2 local numbers, architecture |
| TS 23.218 | V17.0.0 | ISC, iFC, service invocation (§6.9.2.5: ServiceInfo only in REGISTER) |
| TS 29.228 | V17.1.0 | iFC format and matching (Annex B, C, F), as vectorcore-IMS; `docs/ifc.md` |
| TS 24.173 | V17.2.0 | MMTel overview |
| TS 24.604 | V17.0.0 | CDIV (call forwarding) |
| TS 24.605 | V17.0.0 | CONF |
| TS 24.147 | V17.1.0 | Conferencing: the focus (§5.3.2), the notification service (§5.3.3) |
| TS 23.003 | V17.11.0 | §13.10 default conference factory URI, §16.2 BSF address |
| TS 24.607 | V17.0.0 | OIP/OIR (caller ID) |
| TS 24.608 | V17.0.0 | TIP/TIR |
| TS 24.610 | V17.0.0 | HOLD |
| TS 24.611 | V17.0.0 | ACR/CB (barring) |
| TS 24.615 | V17.0.0 | CW (call waiting) |
| TS 24.629 | V17.0.0 | ECT (transfer) |
| TS 24.628 | V17.0.0 | Announcements (§4.2.4, Annex D) (M5); the only Rel-17 version |
| TS 24.390 | V17.0.0 | USSD over IMS: the USSI AS for requests of the user (§4.5.2, §4.5.4.2), info package and XML document (§5.1) (`roles/tas/ussd`); the only Rel-17 version |
| TS 24.606 | V17.0.0 | MWI (message waiting indication); the only Rel-17 version. `roles/voicemail` is the notifier (§4.7.2.5) |
| TS 23.040 | V17.3.0 | SMS: Special SMS Message Indication (§9.2.3.24.2), addresses (§9.1.2.5), for message waiting by SMS (`roles/voicemail`) |
| TS 23.038 | V17.0.0 | SMS data coding: message waiting groups (§4) (`roles/voicemail`); the only Rel-17 version |
| GSMA TS.46 | V3.0 (06 January 2025) | Visual Voicemail Interface Specification: IMAP profile, SMS between phone and server (`internal/imap`, `roles/voicemail`). Its copyright does not allow a copy here. Which parts: `docs/plans/m6.1-visual-voicemail.md` |
| SMPP | v3.4, Issue 1.2 (12-Oct-1999) | Protocol to the SMSC (`internal/smpp`); SMPP Developers Forum, smpp.org |
| TS 24.196 | V17.0.0 | eCNAM: caller name on incoming calls (M3, not built); the only Rel-17 version |
| TS 24.623 | V17.2.0 | XCAP over Ut (simservs documents) |
| TS 24.109 | V17.2.0 | GBA: the phone's login with a bootstrapped key (Ua, §5.2), bootstrapping (Ub, §4), X-3GPP-Intended-Identity (§G.2) |
| TS 29.109 | V17.1.0 | GBA: Zn (NAF to BSF, §5.2), result codes (§6.2.2), user security settings (Annex A); Zh is in vectorcore-BSF |
| TS 33.220 | V17.4.0 | GBA architecture (§4.4.6, §4.5.2), key length (Annex B), Ua protocol identifiers (Annex H) |
| TS 33.222 | V17.2.0 | Access to a NAF over HTTPS (not built: XCAP is plain HTTP) |
| TS 29.328 | V17.5.0 | Sh procedures: repository data, Sh-Pull / Sh-Update / Sh-Subs-Notif / Sh-Notif (§6.1), AS permission list (§6.2), Sh-Data XML (Annex D) |
| TS 29.329 | V17.0.0 | Sh Diameter: UDR/UDA, PUR/PUA, SNR/SNA, PNR/PNA, result codes (§6.2), feature list (table 7.1.1, Notif-Eff); the only Rel-17 version |
| TS 29.229 | V17.3.0 | §7.2 Supported-Features negotiation, used by Sh (TS 29.329 §7.1) |
| TS 29.364 | V17.0.0 | MMTel service data in the HSS for AS interoperability: Service-Indication "MMTEL-Services" (§7.2.0), the `MMTelServices` document (§7.2.1), Sh use (§8.1); the only Rel-17 version |
| TS 32.299 | V17.1.0 | Ro: Diameter credit control, message contents (§6.4), AVPs (§7) (M4); the balance for USSD (§7.2.172) |
| TS 32.260 | V17.5.0 | IMS online charging: triggers and flows (§5.3), IMS-Information (§6.3) (M4) |
| TS 32.275 | V17.3.0 | MMTel charging: the forwarding user (§5.1.1.7, §5.3.2.1.1), conferences (§5.3.2.1.4), MMTel-Information (§6.3) (M4) |
| TS 32.240 | V17.11.0 | Charging architecture and field categories (§5.4) (M4) |
| TS 22.082 | V17.0.0 | GSM call forwarding (stage 1): limits where TS 24.604 leaves them to the operator |
| TS 22.084 | V17.0.0 | GSM multiparty (stage 1): the size of a conference where the IMS documents set none |
| GSMA IR.92 | 17.0 (18 July 2022) | VoLTE profile: §2.3 supplementary services and their XCAP configuration |
| GSMA NG.114 | 9.0 | VoNR profile; its Release 18 references (data channel, a QoS note) are outside the TAS's scope |
| ITU-T G.711 | 11/1988 | A-law and µ-law (`internal/mixer`) |
| ITU-T G.722 | 11/1988 | HD audio, 64 kbit/s, and joining it with G.711 (§I.7, §I.8) (`internal/mixer`). The 09/2012 edition could not be downloaded; the code gives the same output as the ITU's current test files |

RFCs used so far (IETF RFCs are not versioned): RFC 3261, RFC 3263, RFC 3325 (Privacy "id"),
RFC 3326 (Reason), RFC 3550 and RFC 3551 (RTP, RTCP, audio payloads), RFC 3262
(PRACK), RFC 3311 (UPDATE), RFC 3515 (REFER), RFC 4028 (session timers), RFC 5057 (several usages of
a dialog), RFC 5621 (SDP in a multipart body), RFC 6086 (INFO, Recv-Info) and RFC 6665 (SUBSCRIBE, NOTIFY), all in `internal/ua`, RFC 3842 (message-summary, MWI), RFC 3840 (`automata`, `actor` in Contact) and RFC 4733 (keys pressed), for `roles/voicemail`, RFC 3966 (tel URI), RFC 3501 (IMAP), RFC 2831 (DIGEST-MD5), RFC 2087 (QUOTA), RFC 5464 (METADATA), RFC 5530 (response codes), RFC 2045, RFC 2046 and RFC 5322 (messages), for visual voicemail (`internal/imap`), RFC 4458 (`cause=` and
`target=`, voicemail URIs) and RFC 8119
(`cause=380`), RFC 4566 (SDP media), RFC 4694 (`rn`, `npdi`), RFC 4745 (common policy: the
CDIV rules), RFC 4825 (XCAP, If-Match), RFC 4967 (`user=dialstring`), RFC 5502 (P-Served-User), RFC 6228 (199), RFC 7044
(History-Info), RFC 7090 (PSAP callback indicator), RFC 7315 (P-Charging-Vector).

For M4 (Ro), used by `internal/ro`: RFC 6733 (Diameter base), RFC 3588 §8.15 (the
Termination-Cause values, which RFC 6733 leaves to IANA) and RFC 4006 (Diameter credit control), the RFC TS 32.299 V17.1.0
names [402]. RFC 8506 replaced it at the IETF; the pinned TS does not refer to it.

For M5 (announcements): RFC 5009 (P-Early-Media), RFC 3262, RFC 3312 (preconditions, `internal/sdp/qos.go`), RFC 6432 (Q.850
causes in a response) and TS 29.163 table 18 (SIP code to cause), taken from vectorcore-IMS, which pins it at V17.3.0.
The WAV format is from IBM and Microsoft, "Multimedia Programming Interface and Data Specifications 1.0" (1991);
OPEN: written from general knowledge, the document was not read here.

For `cmd/xcapcheck`: RFC 3310 (HTTP Digest AKA), and Milenage (TS 35.206, test data TS 35.207), taken from
vectorcore-hss `internal/crypto` (V16.0.0 of the test data); these two are not read or pinned here.

Not 3GPP, to add when a module needs them: ATIS caller name (CNAM) documents and the CNAM
provider's interface.
