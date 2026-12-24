package sdp

import (
	"strings"
	"testing"
)

func TestQoS(t *testing.T) {
	for _, c := range []struct {
		name, in       string
		ok, met, must  bool
		want, unwanted string
	}{
		// testdata/pcaps/volte-iphone-nokia-calls.pcap frame 14.
		{"iPhone", "a=des:qos optional local sendrecv|a=curr:qos local none|a=des:qos optional remote sendrecv|a=curr:qos remote none", true, false, false,
			"a=curr:qos local sendrecv|a=curr:qos remote none|a=des:qos optional local sendrecv|a=des:qos optional remote sendrecv|a=conf:qos remote sendrecv", ""},
		{"reserved", "a=curr:qos local sendrecv|a=curr:qos remote none|a=des:qos mandatory local sendrecv|a=des:qos none remote sendrecv", true, true, true,
			"a=curr:qos local sendrecv|a=curr:qos remote sendrecv|a=des:qos none local sendrecv|a=des:qos mandatory remote sendrecv", "a=conf"},
		// RFC 3312 table 4: send and recv change places.
		{"one way", "a=curr:qos local send|a=curr:qos remote none|a=des:qos mandatory local send|a=des:qos none local recv", true, false, true,
			"a=curr:qos remote recv|a=des:qos none local sendrecv|a=des:qos mandatory remote recv|a=des:qos none remote send|a=conf:qos remote sendrecv", ""},
		{"none", "a=sendrecv", false, false, false, "", ""},
		{"end to end", "a=curr:qos e2e none|a=des:qos mandatory e2e sendrecv", false, false, false, "", ""},
	} {
		m, err := Parse([]byte("v=0\r\nm=audio 4000 RTP/AVP 0\r\n" + strings.ReplaceAll(c.in, "|", "\r\n") + "\r\n"))
		if err != nil {
			t.Fatal(err)
		}
		q, ok := ParseQoS(m[0])
		if ok != c.ok || ok && (q.Met() != c.met || q.Mandatory() != c.must) {
			t.Errorf("%s: %+v %v", c.name, q, ok)
		}
		if !ok {
			continue
		}
		got := strings.Join(q.Answer(), "|")
		if !strings.Contains(got, c.want) || c.unwanted != "" && strings.Contains(got, c.unwanted) {
			t.Errorf("%s: %s", c.name, got)
		}
	}
}
