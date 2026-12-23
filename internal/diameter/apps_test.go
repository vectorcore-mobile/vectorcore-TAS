package diameter

import (
	"context"
	"testing"
	"time"

	"vectorcore-tas/internal/diameter/codec"
)

// TestBaseApplication: an application of no vendor goes in a plain
// Auth-Application-Id, the vendor's in Vendor-Specific-Application-Id, and
// having only the first in common is enough.
func TestBaseApplication(t *testing.T) {
	const credit = 4
	l := listen(t, TransportTCP)
	sc := testConfig("unused:1", "server", "client")
	sc.VendorID, sc.AppIDs, sc.BaseAppIDs = 0, nil, []uint32{credit}
	srv := newPeer(t, sc, nil)
	go func() {
		if c, err := l.Accept(); err == nil {
			_ = srv.RunInbound(context.Background(), c)
		}
	}()
	cc := testConfig(l.Addr().String(), "client", "server")
	cc.BaseAppIDs = []uint32{credit}
	p := newPeer(t, cc, nil)
	start(t, p)
	waitState(t, p, StateOpen)

	c := listen(t, TransportTCP)
	conn, err := Dial(TransportTCP, c.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := p.capabilities(codec.NewRequest(codec.CmdCapabilitiesExchange, 0), conn)
	plain := m.FindAVPs(codec.CodeAuthApplicationID, 0)
	if len(plain) != 1 {
		t.Fatalf("%d plain Auth-Application-Id, want 1", len(plain))
	}
	if v, _ := plain[0].Uint32(); v != credit {
		t.Errorf("plain application %d", v)
	}
	vs := m.FindAVPs(codec.CodeVendorSpecificApplicationID, 0)
	if len(vs) != 1 {
		t.Fatalf("%d Vendor-Specific-Application-Id, want 1", len(vs))
	}
	kids, _ := codec.DecodeGrouped(vs[0])
	for _, k := range kids {
		if v, _ := k.Uint32(); k.Code == codec.CodeAuthApplicationID && v != testApp {
			t.Errorf("vendor application %d", v)
		}
	}

	cc.AppIDs, cc.BaseAppIDs = nil, nil
	if cc.Validate() == nil {
		t.Error("no application accepted")
	}
}

func TestByApplication(t *testing.T) {
	var got uint32
	h := ByApplication(map[uint32]RequestHandler{
		4: func(m *codec.Message) *codec.Message { got = 4; return codec.NewAnswer(m).Build() },
		7: func(m *codec.Message) *codec.Message { got = 7; return codec.NewAnswer(m).Build() },
	})
	if h(codec.NewRequest(274, 7).Build()) == nil || got != 7 {
		t.Errorf("handler %d", got)
	}
	if h(codec.NewRequest(274, 5).Build()) != nil {
		t.Error("unknown application answered")
	}
}
