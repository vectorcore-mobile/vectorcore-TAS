# Captures

Golden captures for tests. Anonymise every capture before committing it: no real phone
numbers, IMSIs, IMEIs, names or public addresses (CLAUDE.md §6).

| Capture | From | Used by |
|---|---|---|
| `volte-iphone-mo-remote-bye.pcap` | vectorcore-IMS `testdata/pcaps/` at 93861bf (already anonymised there) | `internal/proxy` replay; `roles/tas` local numbering (frame 20) |
| `volte-iphone-nokia-calls.pcap` | the same | `internal/proxy` replay |
| `volte-nokia-udp-register-tcp-call.pcap` | the same | `roles/tas` local numbering (frame 41) |
| `xcap-iphone-01.pcap` … `xcap-iphone-09.pcap` | iPhone XCAP (Ut) against the vectorcore-xcap-Asterisk probe, 2026-06-26 (`temp/xcap/XCAP-01..09.pcap`, 99 requests), anonymised with `http` (each file has its own made-up number) | `roles/tas/ut` replay; quirk `xcap.quirks.document_type_for_elements` (`-03`) |
| `xcap-iphone-10.pcap` | iPhone XCAP against this TAS, 2026-12-23 (`temp/xcap/xcap-11.pcap`): the user's display name in the XUI; anonymised with `http` and `name=` | quirk `xcap.quirks.name_in_xui` |

They were taken at the P-CSCF (phone side), not on ISC: the local numbering tests take the
Request-URI the phone sent and put it in an ISC request built as TS 24.229 §5.4.3.2 step 5
describes. Replace them with an ISC capture once the TAS runs in the lab.

New captures: anonymise with `python3 -I tools/anonymize_pcap.py in.pcap out.pcap`
(copied from vectorcore-IMS `tools/`; changed here: the `http` argument keeps HTTP
messages too, for XCAP captures, and `name=OLD:NEW` replaces a name).
