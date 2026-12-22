package quirks

import "testing"

// The fixture test replaying testdata/pcaps/xcap-iphone-cfu.pcap through the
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
