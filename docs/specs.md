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
| TS 24.173 | not pinned | MMTel overview |
| TS 24.604 | not pinned | CDIV (call forwarding) |
| TS 24.605 | not pinned | CONF |
| TS 24.607 | not pinned | OIP/OIR (caller ID) |
| TS 24.608 | not pinned | TIP/TIR |
| TS 24.610 | not pinned | HOLD |
| TS 24.611 | not pinned | ACR/CB (barring) |
| TS 24.615 | not pinned | CW (call waiting) |
| TS 24.629 | not pinned | ECT (transfer) |
| GSMA IR.92 | not pinned | VoLTE profile |
| GSMA NG.114 | not pinned | VoNR profile |

RFCs used so far (IETF RFCs are not versioned): RFC 3261, RFC 3263, RFC 3966 (tel URI),
RFC 4458 and RFC 8119 (`cause=380`), RFC 5502 (P-Served-User), RFC 7044 (History-Info),
RFC 7315 (P-Charging-Vector).

Not 3GPP, to add when a module needs them: ATIS caller name (CNAM) documents and the CNAM
provider's interface.
