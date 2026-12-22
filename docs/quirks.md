# Quirks

Departures from the specifications to work with real phones or network elements. Each one
needs an evidence pcap, an on/off setting and a test (CLAUDE.md §5).

## Element PUT with the document's Content-Type (iPhone XCAP)

| | |
|---|---|
| Setting | `xcap.quirks.document_type_for_elements` (example config: `true`) |
| Departs from | RFC 4825 §8.2.2: a PUT of an element must carry `application/xcap-el+xml`, else 415 |
| Who | iPhone (iOS, `User-Agent: 3gpp-gba`): every element PUT carries `application/vnd.etsi.simservs+xml`, the document's type |
| Evidence | `testdata/pcaps/xcap-iphone-cfu.pcap` frames 5, 9, 15, 19, 25, 27 |
| Code | `roles/tas/quirks` `ElementPutType`, used by `roles/tas/ut` |
| Test | `roles/tas/quirks` `TestElementPutType`; `roles/tas/ut` `TestCaptureDocumentTypeForElements` replays the capture on and off |

On: an element PUT with either type is taken. Off: the iPhone cannot change any setting (415).
