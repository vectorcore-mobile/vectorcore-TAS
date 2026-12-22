package ut

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"vectorcore-tas/internal/xcap"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

const impu = "sip:+15550100@ims.example.net"

// The iPhone's request bodies (temp/xcap/XCAP-01.pcap frames 14, 54, 74;
// XCAP-02 frame 114; XCAP-03 frame 127), numbers anonymised.
const (
	cwOff     = `<ss:communication-waiting xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap" active="false"/>`
	cdivWhole = `<ss:communication-diversion xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap" active="true">
<cp:ruleset xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<cp:rule xmlns:cp="urn:ietf:params:xml:ns:common-policy" id="CFU">
<cp:conditions xmlns:cp="urn:ietf:params:xml:ns:common-policy"/>
<cp:actions xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<ss:forward-to xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap">
<ss:target xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap">tel:+15550122</ss:target>
</ss:forward-to>
</cp:actions>
</cp:rule>
</cp:ruleset>
</ss:communication-diversion>`
	cfuOn = `<cp:rule xmlns:cp="urn:ietf:params:xml:ns:common-policy" id="CFU">
<cp:conditions xmlns:cp="urn:ietf:params:xml:ns:common-policy"/>
<cp:actions xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<ss:forward-to xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap">
<ss:target xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap">tel:15550111;phone-context=ims.example.net</ss:target>
</ss:forward-to>
</cp:actions>
</cp:rule>`
	cfuOff = `<cp:rule xmlns:cp="urn:ietf:params:xml:ns:common-policy" id="CFU">
<cp:conditions xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<ss:rule-deactivated xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap"/>
</cp:conditions>
<cp:actions xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<ss:forward-to xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap">
<ss:target xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap">tel:15550111;phone-context=ims.example.net</ss:target>
</ss:forward-to>
</cp:actions>
</cp:rule>`
	noID = `<cp:rule xmlns:cp="urn:ietf:params:xml:ns:common-policy" id="">
<cp:conditions xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<ss:rule-deactivated xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap"/>
</cp:conditions>
<cp:actions xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<ss:forward-to xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap">
<ss:target xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap"></ss:target>
</ss:forward-to>
</cp:actions>
</cp:rule>`
	// The starting CFU rule as the iPhone would write it back to turn CFU
	// off when it had never been on.
	cfuStarting = `<cp:rule xmlns:cp="urn:ietf:params:xml:ns:common-policy" id="CFU"><cp:conditions><ss:rule-deactivated xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap"/></cp:conditions><cp:actions><ss:forward-to xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap"><ss:target xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap"/></ss:forward-to></cp:actions></cp:rule>`
)

const query = "xmlns(ss=http://uri.etsi.org/ngn/params/xml/simservs/xcap)xmlns(cp=urn:ietf:params:xml:ns:common-policy)"

func sel(t *testing.T, node string) *xcap.Selector {
	t.Helper()
	u, err := url.ParseRequestURI("/simservs.ngn.etsi.org/users/" + impu + "/simservs.xml/~~/" + node + "?" + query)
	if err != nil {
		t.Fatal(err)
	}
	r, err := xcap.ParseRef("/", u.EscapedPath(), u.RawQuery, simservs.NS)
	if err != nil {
		t.Fatal(err)
	}
	return r.Node
}

const (
	cw   = "simservs/ss:communication-waiting"
	cdiv = "simservs/ss:communication-diversion"
	cfu  = "simservs/ss:communication-diversion/cp:ruleset/cp:rule%5B@id=%22CFU%22%5D"
)

func rig() (*Ops, *store.MemoryHSS) {
	f := store.NewMemoryHSS()
	return &Ops{Store: store.New(f, true, slog.New(slog.NewTextHandler(io.Discard, nil)))}, f
}

func hssDoc(f *store.MemoryHSS) string {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return string(f.Data[impu].ServiceData)
}

func conflictKind(err error) string {
	var c *xcap.Conflict
	if errors.As(err, &c) {
		return c.Kind
	}
	return ""
}

func TestStartingDocument(t *testing.T) {
	o, f := rig()
	ctx := context.Background()
	a, err := o.Get(ctx, impu, nil)
	if err != nil || a.ETag != store.NoData || a.ContentType != simservs.MIMEType {
		t.Fatalf("%+v %v", a, err)
	}
	cd, err := simservs.ParseCDIV(a.Body)
	if err != nil || cd == nil || len(cd.Rules) != 5 {
		t.Fatalf("%v %v\n%s", cd, err, a.Body)
	}
	for i, id := range []string{"CFU", "CFB", "CFNR", "CFNRc", "CFNL"} {
		r := cd.Rules[i]
		if r.ID != id || !r.HasCondition("rule-deactivated") || r.Forward == nil || r.Forward.Target != "" {
			t.Errorf("rule %d: %+v", i, r)
		}
	}
	// IR.92 §2.3.2: one rule per request, by id, returned exactly.
	a, err = o.Get(ctx, impu, sel(t, cfu))
	if err != nil || a.ContentType != TypeElement || !strings.HasPrefix(string(a.Body), `<cp:rule `) ||
		strings.Count(string(a.Body), "<cp:rule ") != 1 || !strings.Contains(string(a.Body), `id="CFU"`) {
		t.Errorf("rule GET: %s %v", a.Body, err)
	}
	if _, err := o.Get(ctx, impu, sel(t, cw)); !errors.Is(err, xcap.ErrNoMatch) {
		t.Errorf("CW: %v", err)
	}
	if hssDoc(f) != "" {
		t.Error("a GET wrote to the HSS")
	}
}

// The iPhone's sequence: CW off, CFU set by a whole communication-diversion
// element, rule GET, CFU off keeping the target, CFU on.
func TestIPhoneFlow(t *testing.T) {
	o, f := rig()
	ctx := context.Background()

	a, err := o.Put(ctx, impu, sel(t, cw), []byte(cwOff), "")
	if err != nil || a.ETag != "0" {
		t.Fatalf("CW: %+v %v", a, err)
	}
	if d := hssDoc(f); !strings.Contains(d, "complete-communication-waiting") || !strings.Contains(d, `active="false"`) ||
		strings.Contains(d, "communication-diversion") {
		t.Errorf("HSS after CW:\n%s", d)
	}
	if a, err := o.Get(ctx, impu, sel(t, cw)); err != nil || string(a.Body) != cwOff || a.ETag != "0" {
		t.Errorf("CW GET: %s %v", a.Body, err)
	}

	if a, err = o.Put(ctx, impu, sel(t, cdiv), []byte(cdivWhole), ""); err != nil || a.ETag != "1" {
		t.Fatalf("CDIV: %+v %v", a, err)
	}
	d := hssDoc(f)
	if !strings.Contains(d, "tel:+15550122") || strings.Contains(d, `id="CFB"`) {
		t.Errorf("HSS after CDIV:\n%s", d)
	}
	// The other starting rules are back in the view; CFU is the user's.
	a, err = o.Get(ctx, impu, nil)
	if cd, _ := simservs.ParseCDIV(a.Body); err != nil || cd == nil || len(cd.Rules) != 5 || cd.Rules[0].Forward.Target != "tel:+15550122" {
		t.Errorf("view: %s %v", a.Body, err)
	}

	if a, err = o.Put(ctx, impu, sel(t, cfu), []byte(cfuOff), "1"); err != nil || a.ETag != "2" {
		t.Fatalf("CFU off: %+v %v", a, err)
	}
	if a, err := o.Get(ctx, impu, sel(t, cfu)); err != nil || string(a.Body) != cfuOff {
		t.Errorf("GET after PUT:\n%s\n%v", a.Body, err)
	}
	if d := hssDoc(f); !strings.Contains(d, "rule-deactivated") || !strings.Contains(d, "phone-context") {
		t.Errorf("HSS after CFU off (target kept):\n%s", d)
	}
	if _, err = o.Put(ctx, impu, sel(t, cfu), []byte(cfuOn), ""); err != nil {
		t.Fatalf("CFU on: %v", err)
	}
	doc, err := o.Store.Get(ctx, impu)
	if err != nil {
		t.Fatal(err)
	}
	c, err := simservs.ParseCDIV(doc.XML)
	if err != nil || c.Select(simservs.Call{Event: simservs.Setup}) == nil ||
		c.Select(simservs.Call{Event: simservs.Setup}).Forward.Target != "tel:15550111;phone-context=ims.example.net" {
		t.Errorf("stored CFU:\n%s\n%v", doc.XML, err)
	}
}

func TestRefused(t *testing.T) {
	o, f := rig()
	ctx := context.Background()
	if _, err := o.Put(ctx, impu, sel(t, cw), []byte(cwOff), ""); err != nil {
		t.Fatal(err)
	}
	// XCAP-02 frame 114: a rule with an empty id is not valid (RFC 4745 §13).
	if _, err := o.Put(ctx, impu, sel(t, "simservs/ss:communication-diversion/cp:ruleset/cp:rule%5B@id=%22%22%5D"), []byte(noID), ""); conflictKind(err) == "" {
		t.Errorf("empty id: %v", err)
	}
	// RFC 4825 §7.11: If-Match of another version.
	for _, tag := range []string{"7", store.NoData} {
		if _, err := o.Put(ctx, impu, sel(t, cfu), []byte(cfuOn), tag); !errors.Is(err, store.ErrPrecondition) {
			t.Errorf("If-Match %s: %v", tag, err)
		}
	}
	// A change in the HSS since the view was read (no Sh-Notif yet): the
	// store refuses on the view's entity tag.
	f.Mu.Lock()
	r := f.Data[impu]
	r.SequenceNumber = 9
	f.Data[impu] = r
	f.Mu.Unlock()
	if _, err := o.Put(ctx, impu, sel(t, cfu), []byte(cfuOn), ""); !errors.Is(err, store.ErrPrecondition) {
		t.Errorf("stale view: %v", err)
	}
	f.Mu.Lock()
	r.SequenceNumber = 0
	f.Data[impu] = r
	f.Mu.Unlock()
	// A service the TAS does not keep (decision 3).
	if _, err := o.Put(ctx, impu, sel(t, "simservs/ss:incoming-communication-barring"),
		[]byte(`<ss:incoming-communication-barring xmlns:ss="`+simservs.NS+`"/>`), ""); conflictKind(err) != "constraint-failure" {
		t.Errorf("barring: %v", err)
	}
	// Schema: CW with content.
	if _, err := o.Put(ctx, impu, sel(t, cw), []byte(`<ss:communication-waiting xmlns:ss="`+simservs.NS+`">x</ss:communication-waiting>`), ""); conflictKind(err) != "schema-validation-error" {
		t.Errorf("CW content: %v", err)
	}
	if _, err := o.Put(ctx, impu, nil, []byte(cwOff), ""); !errors.Is(err, ErrWholeDocument) {
		t.Errorf("whole: %v", err)
	}
}

func TestNotAuthorized(t *testing.T) {
	o, f := rig()
	f.Set(impu, []byte(`<MMTelServices xmlns="`+simservs.NS+`"><complete-communication-diversion><communication-diversion/>`+
		`<operator-communication-diversion authorized="false"/></complete-communication-diversion></MMTelServices>`))
	if _, err := o.Put(context.Background(), impu, sel(t, cfu), []byte(cfuOn), ""); conflictKind(err) != "constraint-failure" {
		t.Errorf("%v", err)
	}
}

// Back to where it started: the data goes from the HSS.
func TestBackToNothing(t *testing.T) {
	o, f := rig()
	ctx := context.Background()
	if _, err := o.Put(ctx, impu, sel(t, cfu), []byte(cfuOn), store.NoData); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Put(ctx, impu, sel(t, cw), []byte(cwOff), "0"); err != nil {
		t.Fatal(err)
	}
	a, err := o.Delete(ctx, impu, sel(t, cw), "1")
	if err != nil || a.ETag != "2" || strings.Contains(hssDoc(f), "waiting") {
		t.Fatalf("DELETE CW: %+v %v\n%s", a, err, hssDoc(f))
	}
	if _, err := o.Delete(ctx, impu, sel(t, cw), ""); !errors.Is(err, xcap.ErrNoMatch) {
		t.Errorf("DELETE again: %v", err)
	}
	// CFU written back as the starting rule: nothing is left.
	a, err = o.Put(ctx, impu, sel(t, cfu), []byte(cfuStarting), "2")
	if err != nil || a.ETag != store.NoData || hssDoc(f) != "" {
		t.Fatalf("CFU starting: %+v %v\n%s", a, err, hssDoc(f))
	}
	if a, err := o.Get(ctx, impu, nil); err != nil || a.ETag != store.NoData {
		t.Errorf("GET: %+v %v", a, err)
	}
}
