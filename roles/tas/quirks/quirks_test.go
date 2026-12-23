package quirks

import "testing"

// The fixture test replaying testdata/pcaps/xcap-iphone-03.pcap through the
// XCAP server, on and off, is roles/tas/ut TestCaptureDocumentTypeForElements.
func TestElementPutType(t *testing.T) {
	const doc = "application/vnd.etsi.simservs+xml"
	for _, c := range []struct {
		ctype string
		on    bool
		want  bool
	}{
		{ElementType, false, true},
		{"Application/XCAP-EL+XML; charset=UTF-8", false, true},
		{doc, false, false},
		{doc, true, true},
		{doc + "; charset=utf-8", true, true},
		{"", true, false},
		{"text/xml", true, false},
		{"bad;;", true, false},
	} {
		if got := ElementPutType(c.ctype, doc, c.on); got != c.want {
			t.Errorf("%q on=%v: %v", c.ctype, c.on, got)
		}
	}
}

// The fixture test replaying testdata/pcaps/xcap-iphone-10.pcap is roles/tas/ut
// TestCaptureNameInXUI.
func TestXUI(t *testing.T) {
	const uri = "sip:+15550100001@ims.example.net"
	for _, c := range []struct {
		in   string
		on   bool
		want string
	}{
		{uri, true, uri},
		{uri, false, uri},
		{`"Test Phone" <` + uri + `>`, true, uri},
		{`"Test Phone" <` + uri + `>`, false, `"Test Phone" <` + uri + `>`},
		{`"a<b" <` + uri + `>`, true, uri},
		{`Test <tel:+15550100001>`, true, "tel:+15550100001"},
		{`"Test" <` + uri, true, `"Test" <` + uri},
		{"<>", true, "<>"},
		{"", true, ""},
	} {
		if got := XUI(c.in, c.on); got != c.want {
			t.Errorf("%q on=%v: %q", c.in, c.on, got)
		}
	}
}
