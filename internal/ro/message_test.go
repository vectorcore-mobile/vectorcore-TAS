package ro

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/diameter"
	"vectorcore-tas/internal/diameter/codec"
	"vectorcore-tas/internal/ro/rotest"
)

var groups = map[string]bool{"443/0": true, "456/0": true, "437/0": true, "446/0": true, "458/0": true,
	"873/10415": true, "876/10415": true, "823/10415": true, "833/10415": true, "838/10415": true,
	"2030/10415": true, "2048/10415": true}

// dump writes the AVPs as code/vendor flags value, one per line.
func dump(b *strings.Builder, list []*codec.AVP, indent string) {
	for _, a := range list {
		k := fmt.Sprintf("%d/%d", a.Code, a.VendorID)
		fmt.Fprintf(b, "%s%s %02x", indent, k, a.Flags)
		if groups[k] {
			b.WriteByte('\n')
			kids, _ := codec.DecodeGrouped(a)
			dump(b, kids, indent+" ")
			continue
		}
		printable := len(a.Data) > 0
		for _, c := range a.Data {
			printable = printable && c >= ' ' && c < 0x7f
		}
		if printable {
			fmt.Fprintf(b, " %q\n", a.Data)
		} else {
			fmt.Fprintf(b, " %x\n", a.Data)
		}
	}
}

// TestRequest checks a whole request against TS 32.299 §6.4.2 and the AVP
// numbers and flags of RFC 4006 §8 and TS 32.299 table 7.2.0.1.
func TestRequest(t *testing.T) {
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cause := int32(-200)
	info := Information{Method: "BYE", Role: RoleForwarding, UserSessionID: "in@x", OutgoingSessionID: "out@x",
		Calling: []string{"sip:a@example.net", "tel:+15551230001"}, Called: "tel:+15551230002", Requested: "tel:+15551230003",
		CalledAsserted: []string{"tel:+15551230002"}, RequestAt: at, ResponseAt: at.Add(time.Second), ICID: "icid1",
		OriginatingIOI: "home1", TerminatingIOI: "home2", AccessNetwork: []string{"3GPP-E-UTRAN-FDD"}, From: "<sip:a@example.net>",
		Cause: &cause, Reasons: []string{"Q.850;cause=16"}, Diversion: &Diversion{Mode: 2, Count: 1, Forwarder: "tel:+15551230003"}}
	sv := Service{ContextID: "17.32275@3gpp.org", Subscriptions: []Subscription{{SubscriptionE164, user}, {SubscriptionSIPURI, "sip:a@example.net"}},
		RatingGroup: p32(7), ServiceID: p32(8), Equipment: "490154203237518"}
	r := ccr{sessionID: "s1", typ: Termination, number: 3, at: at, used: p32(9), reason: new(reasonFinal), cause: CauseLogout, information: info.AVP()}
	m := r.message(testConfig(), "ocs1.example.net", sv)
	m.AVPs = append(m.AVPs[:9:9], m.AVPs[10:]...) // Origin-State-Id differs each run
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if m, err = codec.DecodeMessage(bytes.NewReader(b), 4096); err != nil {
		t.Fatal(err)
	}
	if h := m.Header; h.CommandCode != 272 || h.AppID != 4 || h.Flags != codec.FlagRequest|codec.FlagProxiable {
		t.Errorf("header %+v", h)
	}
	ntp := func(x time.Time) string {
		return fmt.Sprintf("%08x", uint32(x.Sub(time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC))/time.Second))
	}
	var got strings.Builder
	dump(&got, m.AVPs, "")
	want := `263/0 40 "s1"
264/0 40 "tas.example.net"
296/0 40 "example.net"
283/0 40 "example.net"
293/0 40 "ocs1.example.net"
258/0 40 00000004
461/0 40 "17.32275@3gpp.org"
416/0 40 00000003
415/0 40 00000003
55/0 40 ` + ntp(at) + `
443/0 40
 450/0 40 00000000
 444/0 40 "15551230001"
443/0 40
 450/0 40 00000002
 444/0 40 "sip:a@example.net"
295/0 40 00000001
455/0 40 00000001
456/0 40
 872/10415 c0 00000002
 446/0 40
  420/0 40 00000009
 439/0 40 00000008
 432/0 40 00000007
458/0 00
 459/0 00 00000000
 460/0 00 "490154203237518"
873/10415 c0
 876/10415 c0
  823/10415 c0
   824/10415 c0 "BYE"
  829/10415 c0 00000002
  862/10415 c0 00000006
  830/10415 c0 "in@x"
  2320/10415 c0 "out@x"
  831/10415 c0 "sip:a@example.net"
  831/10415 c0 "tel:+15551230001"
  832/10415 c0 "tel:+15551230002"
  1250/10415 c0 "tel:+15551230002"
  1251/10415 c0 "tel:+15551230003"
  833/10415 c0
   834/10415 c0 ` + ntp(at) + `
   835/10415 c0 ` + ntp(at.Add(time.Second)) + `
  838/10415 c0
   839/10415 c0 "home1"
   840/10415 c0 "home2"
  841/10415 c0 "icid1"
  861/10415 c0 ffffff38
  3401/10415 c0 "Q.850;cause=16"
  1263/10415 c0 "3GPP-E-UTRAN-FDD"
  2708/10415 c0 "<sip:a@example.net>"
 2030/10415 c0
  2048/10415 c0
   2031/10415 c0 00000006
   2032/10415 c0 00000002
   2034/10415 c0 00000001
   2035/10415 c0 "tel:+15551230003"
`
	if got.String() != want {
		g, w := strings.Split(got.String(), "\n"), strings.Split(want, "\n")
		for i := range min(len(g), len(w)) {
			if g[i] != w[i] {
				t.Fatalf("line %d: got %s, want %s\n%s", i, g[i], w[i], got.String())
			}
		}
		t.Fatalf("got\n%s", got.String())
	}
}

func TestReadAnswer(t *testing.T) {
	exp := func(code uint32) *codec.AVP {
		return group(codec.CodeExperimentalResult, 0, mand, u32(codec.CodeVendorID, 0, gpp), u32(codec.CodeExperimentalResultCode, 0, code))
	}
	ans := func(avps ...*codec.AVP) *codec.Message {
		return codec.NewAnswer(codec.NewRequest(CmdCreditControl, AppID).Build()).Add(avps...).Build()
	}
	if a, err := ReadAnswer(ans(exp(5011))); err != nil || a.Result != 5011 {
		t.Errorf("experimental: %+v %v", a, err)
	}
	if a, err := ReadAnswer(ans(u32(268, 0, 2001), u32(427, 0, 9))); err != nil || a.Failure != nil {
		t.Errorf("unknown failure handling: %+v %v", a, err)
	}
	for name, m := range map[string]*codec.Message{
		"no result":     ans(),
		"short result":  ans(codec.NewOctetString(268, 0, mand, []byte{1})),
		"broken group":  ans(u32(268, 0, 2001), codec.NewOctetString(456, 0, mand, []byte{1, 2, 3})),
		"money granted": ans(u32(268, 0, 2001), group(456, 0, mand, group(431, 0, mand, group(413, 0, mand)))),
		"a request":     codec.NewRequest(CmdCreditControl, AppID).Build(),
	} {
		if a, err := ReadAnswer(m); err == nil {
			t.Errorf("%s accepted: %+v", name, a)
		}
	}
}

func FuzzReadAnswer(f *testing.F) {
	g := group(456, 0, mand, group(431, 0, mand, u32(420, 0, 60)), u32(268, 0, 2001), u32(448, 0, 30), group(430, 0, mand, u32(449, 0, 0)), u32(868, gpp, 5))
	b, err := codec.NewAnswer(codec.NewRequest(CmdCreditControl, AppID).Build()).
		Add(u32(268, 0, 2001), u32(427, 0, 1), u32(418, 0, 1), g).Build().Encode()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := codec.DecodeMessage(bytes.NewReader(b), 65536)
		if err != nil {
			return
		}
		a, err := ReadAnswer(m)
		if err == nil && a.Result == 0 {
			t.Error("answer without a result accepted")
		}
		if a.Validity < 0 || a.Threshold < 0 {
			t.Errorf("negative time: %+v", a)
		}
	})
}

// TestOverDiameter runs a session, an abort and a re-authorisation over a
// real Diameter connection.
func TestOverDiameter(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	o := rotest.New(map[string]int{user: 1000})
	addr := o.Listen(t, "ocs1.example.net", "tas.example.net")
	c, err := New(testConfig(), log)
	if err != nil {
		t.Fatal(err)
	}
	p, err := diameter.NewPeer(diameter.Config{Name: "ocs", Address: addr, Transport: diameter.TransportTCP,
		LocalFQDN: "tas.example.net", LocalRealm: "example.net", ProductName: "test", PeerFQDN: "ocs1.example.net",
		BaseAppIDs: []uint32{AppID}, DialTimeout: time.Second, CapabilityTimeout: time.Second, DisconnectTimeout: time.Second,
		ReconnectInterval: time.Second, WatchdogInterval: 30 * time.Second, MaxMessageBytes: 65536, QueueLength: 8},
		diameter.ByApplication(map[uint32]diameter.RequestHandler{AppID: c.Handle}), log)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := diameter.NewPool(log, diameter.Backup, p)
	if err != nil {
		t.Fatal(err)
	}
	c.Attach(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	poolCtx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { pool.Start(poolCtx); close(stopped) }()
	defer func() { cancel(); stop(); <-stopped }()
	for !pool.Up() {
		if ctx.Err() != nil {
			t.Fatal("not connected")
		}
		time.Sleep(2 * time.Millisecond)
	}

	stops := make(chan *Stop, 1)
	s, err := c.Start(service(), Information{Method: "INVITE", Called: "tel:+15551230002"}.AVP(), func(s *Stop) { stops <- s })
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Granted(ctx); err != nil {
		t.Fatal(err)
	}
	s.Answered(nil)
	for len(o.Requests()) < 2 {
		time.Sleep(time.Millisecond)
	}
	if r, err := o.Send(ctx, rotest.ReAuth(s.ID(), "tas.example.net")); err != nil || (r != 2002 && r != 2001) {
		t.Errorf("re-auth %d %v", r, err)
	}
	if r, err := o.Send(ctx, rotest.Abort(s.ID(), "tas.example.net")); err != nil || r != 2001 {
		t.Errorf("abort %d %v", r, err)
	}
	select {
	case st := <-stops:
		if st.Reason != StopAborted {
			t.Errorf("stop %v", st)
		}
	case <-ctx.Done():
		t.Fatal("not stopped")
	}
	s.End(CauseLogout, nil)
	if err := c.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if o.Open() != 0 || o.Balance(user) != 1000 {
		t.Errorf("%d open, balance %d", o.Open(), o.Balance(user))
	}
}
