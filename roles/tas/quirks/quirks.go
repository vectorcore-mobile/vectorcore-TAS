// Package quirks holds the TAS's departures from the specifications, made to
// work with real phones and network elements (CLAUDE.md §5). Each has an
// on/off setting, the clause it departs from, an evidence capture in
// testdata/pcaps/ and a test; all are listed in docs/quirks.md.
package quirks

import (
	"mime"
	"strings"

	"vectorcore-tas/internal/sip"
)

// ElementType is the Content-Type an element PUT must carry: RFC 4825 §8.2.2
// "If the MIME type in the Content-Type header field of the request is not
// equal to the type in the Content-Type header field of the request that
// would be returned by a GET of that resource (application/xcap-el+xml for an
// element) ... the server MUST reject the request with a 415".
const ElementType = "application/xcap-el+xml"

// ElementPutType reports whether a PUT of an element with this Content-Type
// is taken. With documentType on (setting xcap.quirks.document_type_for_elements),
// the application usage's document type is taken too.
//
// Quirk: the iPhone sends every element PUT as documentType
// (application/vnd.etsi.simservs+xml), departing from RFC 4825 §8.2.2.
// Evidence: testdata/pcaps/xcap-iphone-03.pcap frames 5, 9, 15, 19, 25, 27
// (PUT of communication-waiting, communication-diversion and
// cp:rule[@id="CFU"]).
func ElementPutType(contentType, documentType string, documentTypeOn bool) bool {
	t, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	t = strings.ToLower(t)
	return t == ElementType || (documentTypeOn && t == documentType)
}

// XUI is the URI in an XCAP User Identifier. With nameAddr on (setting
// xcap.quirks.name_in_xui), a name-addr is taken too and its URI returned;
// anything else is returned as it is.
//
// Quirk: when the network gives the user's identity a display name, the iPhone
// sends `"Name" <sip:...>` as XUI and in X-3GPP-Intended-Identity. GSMA IR.92
// 17.0 §2.3.2: "As XCAP User Identity (XUI) the UE must use the default public
// user identity received in P-Associated-URI", which is a URI ("a SIP URI
// representing the public user identity", TS 24.623 §5.3.1.2.1); the iPhone
// takes the whole header value. A display name is allowed in that header
// (TS 24.229 §5.2.2.1: "including any associated display names").
// Evidence: testdata/pcaps/xcap-iphone-10.pcap frame 1.
func XUI(v string, nameAddr bool) string {
	if !nameAddr || !strings.Contains(v, "<") {
		return v
	}
	a, err := sip.ParseNameAddr(v)
	if err != nil {
		return v
	}
	return a.URI
}
