package sh

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const mmtel = `<MMTelServices xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap"><complete-communication-diversion/></MMTelServices>`

func TestNextSequence(t *testing.T) {
	// TS 29.328 §6.1.2.1: n+1; after 65535 comes 1.
	for _, c := range [][2]uint16{{0, 1}, {1, 2}, {65534, 65535}, {65535, 1}} {
		if got := NextSequence(c[0]); got != c[1] {
			t.Errorf("NextSequence(%d) = %d, want %d", c[0], got, c[1])
		}
	}
}

func TestParseShData(t *testing.T) {
	// The layout vectorcore-hss sends (its internal/diameter/sh tests).
	doc := `<?xml version="1.0" encoding="UTF-8"?><Sh-Data>` +
		`<RepositoryData><ServiceIndication>MMTEL-Services</ServiceIndication><SequenceNumber>4</SequenceNumber>` +
		`<ServiceData>` + mmtel + `</ServiceData></RepositoryData>` +
		`<RepositoryData><ServiceIndication>Other</ServiceIndication><SequenceNumber>7</SequenceNumber></RepositoryData>` +
		`<Extension><Extension><DeletedIdentities><IMSPublicIdentity>sip:+15550100@ims.example.net</IMSPublicIdentity>` +
		`</DeletedIdentities></Extension></Extension></Sh-Data>`
	s, err := ParseShData([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	r, ok := s.Find("MMTEL-Services")
	if !ok || r.SequenceNumber != 4 || string(r.ServiceData) != mmtel {
		t.Errorf("MMTEL-Services = %+v %v", r, ok)
	}
	r, ok = s.Find("Other")
	if !ok || r.SequenceNumber != 7 || r.ServiceData != nil {
		t.Errorf("removed data = %+v %v (want ServiceData nil)", r, ok)
	}
	if len(s.Deleted) != 1 || s.Deleted[0] != "sip:+15550100@ims.example.net" {
		t.Errorf("Deleted = %q", s.Deleted)
	}
}

func TestParseShDataRejects(t *testing.T) {
	for name, doc := range map[string]string{
		"no service indication": `<Sh-Data><RepositoryData><SequenceNumber>1</SequenceNumber></RepositoryData></Sh-Data>`,
		"sequence too big":      `<Sh-Data><RepositoryData><ServiceIndication>x</ServiceIndication><SequenceNumber>65536</SequenceNumber></RepositoryData></Sh-Data>`,
		"sequence negative":     `<Sh-Data><RepositoryData><ServiceIndication>x</ServiceIndication><SequenceNumber>-1</SequenceNumber></RepositoryData></Sh-Data>`,
		"other root":            `<Other/>`,
		"not XML":               `x`,
	} {
		if _, err := ParseShData([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEncodeUpdate(t *testing.T) {
	b, err := EncodeUpdate(Repository{ServiceIndication: "MMTEL-Services", SequenceNumber: 3, ServiceData: []byte(mmtel)})
	if err != nil {
		t.Fatal(err)
	}
	s, err := ParseShData(b)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := s.Find("MMTEL-Services"); !ok || r.SequenceNumber != 3 || string(r.ServiceData) != mmtel {
		t.Errorf("round trip = %+v", s)
	}
	validate(t, b)

	// No ServiceData removes the data (TS 29.328 §6.1.2.1 step 6).
	b, err = EncodeUpdate(Repository{ServiceIndication: "MMTEL-Services", SequenceNumber: 4})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("ServiceData")) {
		t.Errorf("removal carries ServiceData: %s", b)
	}
	validate(t, b)
}

func TestEncodeUpdateRejects(t *testing.T) {
	for name, data := range map[string]string{
		"two elements": `<a/><b/>`,
		"text":         `x<a/>`,
		"broken":       `<a>`,
		"empty":        ``,
	} {
		if _, err := EncodeUpdate(Repository{ServiceIndication: "x", ServiceData: []byte(data)}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := EncodeUpdate(Repository{ServiceData: []byte(`<a/>`)}); err == nil {
		t.Error("no Service-Indication: accepted")
	}
}

// validate checks b against ShDataType_Rel17.xsd (TS 29.328 Annex D) when
// xmllint is installed.
func validate(t *testing.T, b []byte) {
	t.Helper()
	lint, err := exec.LookPath("xmllint")
	if err != nil {
		t.Log("xmllint not installed: schema check skipped")
		return
	}
	f := filepath.Join(t.TempDir(), "sh.xml")
	if err := os.WriteFile(f, b, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(lint, "--noout", "--schema", "testdata/ShDataType_Rel17.xsd", f).CombinedOutput()
	if err != nil {
		t.Errorf("not valid Sh-Data: %v\n%s\n%s", err, out, b)
	}
}

func FuzzParseShData(f *testing.F) {
	f.Add([]byte(`<Sh-Data><RepositoryData><ServiceIndication>MMTEL-Services</ServiceIndication><SequenceNumber>4</SequenceNumber><ServiceData>` + mmtel + `</ServiceData></RepositoryData></Sh-Data>`))
	f.Add([]byte(`<Sh-Data><Extension><Extension><DeletedIdentities><IMSPublicIdentity>sip:a@b</IMSPublicIdentity></DeletedIdentities></Extension></Extension></Sh-Data>`))
	f.Add([]byte(`<Sh-Data/>`))
	f.Fuzz(func(t *testing.T, b []byte) {
		s, err := ParseShData(b)
		if err != nil {
			return
		}
		for _, r := range s.Repository {
			if r.ServiceIndication == "" {
				t.Fatal("accepted an empty Service-Indication")
			}
			if r.ServiceData != nil && oneElement(r.ServiceData) == nil {
				// What was read can be written back.
				if _, err := EncodeUpdate(r); err != nil {
					t.Fatalf("cannot write back %+v: %v", r, err)
				}
			}
		}
	})
}

func FuzzOneElement(f *testing.F) {
	f.Add([]byte(mmtel))
	f.Add([]byte(`<a/><b/>`))
	f.Add([]byte(`<!-- c --><a/>`))
	f.Fuzz(func(t *testing.T, b []byte) {
		_ = oneElement(b)
	})
}
