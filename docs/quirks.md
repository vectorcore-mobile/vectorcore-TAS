# Quirks

Departures from the specifications to work with real phones or network elements. Each one
needs an evidence pcap, an on/off setting and a test (CLAUDE.md §5).

## Element PUT with the document's Content-Type (iPhone XCAP)

| | |
|---|---|
| Setting | `xcap.quirks.document_type_for_elements` (example config: `true`) |
| Departs from | RFC 4825 §8.2.2: a PUT of an element must carry `application/xcap-el+xml`, else 415 |
| Who | iPhone (iOS, `User-Agent: 3gpp-gba`): every element PUT carries `application/vnd.etsi.simservs+xml`, the document's type |
| Evidence | `testdata/pcaps/xcap-iphone-03.pcap` frames 5, 9, 15, 19, 25, 27 |
| Code | `roles/tas/quirks` `ElementPutType`, used by `roles/tas/ut` |
| Test | `roles/tas/quirks` `TestElementPutType`; `roles/tas/ut` `TestCaptureDocumentTypeForElements` replays the capture on and off |

On: an element PUT with either type is taken. Off: the iPhone cannot change any setting (415).

## Display name in the XUI (iPhone XCAP)

| | |
|---|---|
| Setting | `xcap.quirks.name_in_xui` (example config: `true`) |
| Departs from | GSMA IR.92 §2.3.2: the XUI is the default public user identity from `P-Associated-URI`, a URI (TS 24.623 §5.3.1.2.1); the iPhone takes the whole header value, name included |
| Who | iPhone (iOS, `User-Agent: 3gpp-gba`), when the user's identity has a display name in the HSS (caller ID name): `"Name" <sip:…>` as XUI, percent-encoded, and in `X-3GPP-Intended-Identity`. Without a name it sends the URI |
| Evidence | `testdata/pcaps/xcap-iphone-10.pcap` frame 1 (without a name: `-01` to `-09`) |
| Code | `roles/tas/quirks` `XUI`, used by `roles/tas/ut` |
| Test | `roles/tas/quirks` `TestXUI`; `roles/tas/ut` `TestCaptureNameInXUI` replays the capture on and off |

On: the URI between `<` and `>` is the user. Off: 404, and the iPhone can neither read nor change
its settings; after that answer it does not ask again until it registers anew (lab, 2026-12-23).
