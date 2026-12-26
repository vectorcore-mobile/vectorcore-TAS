package conference

import (
	"log/slog"
	"net/netip"
	"strings"
	"testing"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sdp"
	"vectorcore-tas/internal/sip"
)

var media = netip.MustParseAddr("192.0.2.30")

// The iPhone's offer after the P-CSCF (temp/tas-02.pcap), shortened.
const iPhone = "v=0\r\no=- 1 1 IN IP4 192.0.2.60\r\ns=-\r\nc=IN IP4 192.0.2.60\r\nt=0 0\r\na=sendrecv\r\n" +
	"m=audio 18984 RTP/AVP 104 110 105 100 8 0 9 96 18 97\r\na=rtpmap:104 AMR-WB/16000\r\na=rtpmap:110 AMR-WB/16000\r\n" +
	"a=rtpmap:105 telephone-event/16000\r\na=rtpmap:100 telephone-event/8000\r\na=ptime:20\r\na=sendrecv\r\n" +
	"a=des:qos optional local sendrecv\r\na=curr:qos local none\r\na=rtpmap:8 PCMA/8000\r\na=rtpmap:0 PCMU/8000\r\n" +
	"a=rtpmap:9 G722/8000\r\na=rtpmap:96 opus/48000/2\r\na=rtpmap:18 G729/8000\r\na=rtpmap:97 telephone-event/48000\r\na=rtcp:18985\r\n"

func TestAnswer(t *testing.T) {
	video := "m=video 5000/2 RTP/AVP 99\r\na=rtpmap:99 H264/90000\r\n"
	for _, c := range []struct {
		name, offer   string
		codec         mixer.Codec
		send, receive bool
		want          []string
	}{
		{"iPhone", iPhone, mixer.G722, true, true, []string{"m=audio 20000 RTP/AVP 9 100\r\n", "b=AS:80\r\n", "a=sendrecv\r\n"}},
		{"video refused", iPhone + video, mixer.G722, true, true, []string{"m=audio 20000 ", "m=video 0 RTP/AVP 99\r\n"}},
		{"no HD", strings.Replace(iPhone, " 9 96", " 96", 1), mixer.PCMA, true, true, []string{"RTP/AVP 8 100\r\n"}},
		{"static types", "v=0\r\nc=IN IP4 192.0.2.60\r\nm=audio 4000 RTP/AVP 0 8\r\n", mixer.PCMU, true, true, []string{"RTP/AVP 0\r\n", "a=sendrecv"}},
		{"hold", strings.ReplaceAll(iPhone, "a=sendrecv", "a=sendonly"), mixer.G722, false, false, []string{"a=recvonly\r\n"}},
		{"listens", strings.ReplaceAll(iPhone, "a=sendrecv", "a=recvonly"), mixer.G722, true, false, []string{"a=sendonly\r\n"}},
		{"inactive", strings.ReplaceAll(iPhone, "a=sendrecv", "a=inactive"), mixer.G722, false, false, []string{"a=inactive\r\n"}},
		{"old hold", strings.Replace(iPhone, "c=IN IP4 192.0.2.60", "c=IN IP4 0.0.0.0", 1), mixer.G722, false, false, []string{"a=sendrecv\r\n"}},
	} {
		var s mixer.Description
		st, b, err := s.Answer([]byte(c.offer), media, 20000, nil)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if st.Codec != c.codec || st.Send != c.send || st.Receive != c.receive {
			t.Errorf("%s: %+v", c.name, st)
		}
		for _, w := range c.want {
			if !strings.Contains(string(b), w) {
				t.Errorf("%s: no %q in\n%s", c.name, w, b)
			}
		}
	}
	for _, bad := range []string{"", "v=0\r\n", "v=0\r\nc=IN IP4 192.0.2.60\r\nm=audio 4000 RTP/AVP 104\r\na=rtpmap:104 AMR-WB/16000\r\n",
		"v=0\r\nc=IN IP4 192.0.2.60\r\nm=audio 0 RTP/AVP 0\r\n", "v=0\r\nm=audio 4000 RTP/AVP 0\r\n"} {
		var s mixer.Description
		if _, _, err := s.Answer([]byte(bad), media, 20000, nil); err == nil {
			t.Errorf("taken: %q", bad)
		}
	}
}

// RFC 3264 §8: the version goes up only with a change.
func TestVersion(t *testing.T) {
	var s mixer.Description
	o := func(b []byte) string { return strings.Split(string(b), "\r\n")[1] }
	a, b := o(s.Offer(media, 20000)), o(s.Offer(media, 20000))
	_, c, _ := s.Answer([]byte(iPhone), media, 20000, nil)
	if a != b || !strings.Contains(a, " 1 IN") || !strings.Contains(o(c), " 2 IN") {
		t.Error(a, b, o(c))
	}
	// Our own offer can be answered by another TAS, and its answer read.
	if st, err := mixer.ReadAnswer(s.Offer(media, 20000)); err != nil || st.Codec != mixer.G722 || len(st.Also) != 3 {
		t.Error(st, err)
	}
}

func TestReferTo(t *testing.T) {
	for v, want := range map[string]referTo{
		"<sip:a@b?Replaces=c%40d%3Bto-tag%3D1%3Bfrom-tag%3D2&Subject=x>": {"sip:a@b", "INVITE", "c@d;to-tag=1;from-tag=2"},
		"<sip:a@b;user=phone;method=bye>":                                {"sip:a@b;user=phone", "BYE", ""},
		"<tel:+15550100002>":                                             {"tel:+15550100002", "INVITE", ""},
	} {
		m := &sip.Message{Method: "REFER"}
		m.Set("Refer-To", v)
		if got, err := parseReferTo(m); err != nil || got != want {
			t.Errorf("%s: %+v %v", v, got, err)
		}
	}
	for _, v := range []string{"", "<sip:a@b>, <sip:c@d>", "<http://x>", "<sip:a@b?Replaces=x%0d%0aVia:y>", "<sip:a@b?Replaces=%zz>"} {
		m := &sip.Message{Method: "REFER"}
		if v != "" {
			m.Set("Refer-To", v)
		}
		if got, err := parseReferTo(m); err == nil {
			t.Errorf("%s: %+v", v, got)
		}
	}
}

// TS 24.605 §4.5.2.2.1 and §4.6.5.
func TestReferredBy(t *testing.T) {
	who := identity{uri: "sip:+15550100001@example.net"}
	for _, c := range []struct{ have, privacy, want string }{
		{"", "", "<sip:+15550100001@example.net>"},
		{"<tel:+1-555-010-0001>", "", "<tel:+1-555-010-0001>"},
		{"<sip:other@example.net>", "", "<sip:+15550100001@example.net>"},
		{"", "header", ""},
		{"<tel:+15550100001>", "header", "<tel:+15550100001>"},
		{"<tel:+15550100001>", "user;id", ""},
	} {
		m := &sip.Message{Method: "REFER"}
		if c.have != "" {
			m.Set("Referred-By", c.have)
		}
		if c.privacy != "" {
			m.Set("Privacy", c.privacy)
		}
		if got := referredBy(m, who); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

// TS 24.605 §4.6.3: a hidden party is named to itself only.
func TestDocumentHidden(t *testing.T) {
	c := &Conference{s: &Service{set: Settings{MaxParties: 6}}, uri: "sip:conf-x@192.0.2.30:5060", log: slog.New(slog.DiscardHandler)}
	a := &party{c: c, n: 1, who: identity{uri: "sip:a@example.net", name: "A & B"}, status: connected}
	b := &party{c: c, n: 2, who: identity{uri: "sip:b@example.net", name: "Bea", hidden: true}, status: onHold}
	c.parties = []*party{a, b}
	v := string(c.document(a, 7))
	for _, w := range []string{`version="7"`, `state="full"`, `entity="sip:conf-x@192.0.2.30:5060"`, "A &amp; B",
		`<user entity="sip:anonymous2@anonymous.invalid"`, "<status>on-hold</status>"} {
		if !strings.Contains(v, w) {
			t.Errorf("no %s in %s", w, v)
		}
	}
	if strings.Contains(v, "sip:b@") || strings.Contains(v, "Bea") {
		t.Error("the hidden party is named: ", v)
	}
	if !strings.Contains(string(c.document(b, 1)), "sip:b@example.net") {
		t.Error("not named to itself")
	}
}

func FuzzAnswer(f *testing.F) {
	f.Add([]byte(iPhone))
	f.Add([]byte("v=0\r\nc=IN IP4 0.0.0.0\r\nm=audio 1 RTP/AVP 0\r\nm= 1 x\r\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		var s mixer.Description
		_, _ = mixer.ReadAnswer(b)
		_, answer, err := s.Answer(b, media, 20000, nil)
		if err != nil {
			return
		}
		// RFC 3264 §6 — as many media lines as in the offer.
		in, _ := sdp.Parse(b)
		out, err := sdp.Parse(answer)
		if err != nil || len(in) != len(out) {
			t.Fatalf("%d media, answer has %d (%v):\n%q", len(in), len(out), err, answer)
		}
	})
}

func FuzzReferTo(f *testing.F) {
	f.Add("<sip:a@b;method=BYE?Replaces=c%40d%3Bto-tag%3D1>")
	f.Add("<tel:+1>")
	f.Fuzz(func(t *testing.T, v string) {
		m := &sip.Message{Method: "REFER"}
		m.Set("Refer-To", v)
		r, err := parseReferTo(m)
		if err == nil && strings.ContainsAny(r.replaces+r.uri, "\r\n") {
			t.Fatalf("%q", r)
		}
	})
}
