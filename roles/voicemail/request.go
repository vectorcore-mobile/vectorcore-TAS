package voicemail

import (
	"errors"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/txn"
)

// This file reads what the network says about a request, and completes what we
// send.

// reasons are the values of the cause parameter that mean the call was
// forwarded to us (RFC 4458 §2.2). 380 is not one of them: that is a service
// number the user dialled (TS 24.229 §5.7.1.22).
var reasons = []string{"302", "404", "408", "480", "486", "487", "503"}

func param(uri, name string) string {
	u, err := sip.ParseURI(uri)
	if err != nil {
		return ""
	}
	v, _ := u.Params.Get(name)
	return v
}

// forwardedFrom returns whose mailbox a forwarded call is for, and why it was
// forwarded; ok is false for a call that was not forwarded. identity is "" when
// the call does not say whose mailbox it is.
//
// RFC 4458 §2: target names the mailbox, cause the reason. TS 24.604
// §4.5.2.6.2.2: without target, the last History-Info entry is ours, with the
// cause, and its "mp" (RFC 7044 §5) names the entry of the user who forwarded.
func forwardedFrom(m *sip.Message) (identity, reason string, ok bool) {
	reason = param(m.RequestURI, "cause")
	target := param(m.RequestURI, "target")
	hist, _ := m.List("History-Info")
	var last sip.NameAddr
	if len(hist) > 0 {
		last, _ = sip.ParseNameAddr(hist[len(hist)-1])
		if reason == "" {
			reason = param(last.URI, "cause")
		}
	}
	known := slices.Contains(reasons, reason)
	if target != "" && (known || reason == "") {
		if id, err := mailboxOf(target); err == nil {
			// §2.3: "the From header is the same as the URI target": the user
			// wants to listen.
			if own, _ := sip.UserKey(asserted(m)); reason == "" && own == id {
				return "", "", false
			}
			return id, reason, true
		}
	}
	if !known {
		return "", "", false
	}
	mp, _ := last.Params.Get("mp")
	for i := len(hist) - 2; i >= 0; i-- {
		n, err := sip.ParseNameAddr(hist[i])
		if err != nil {
			continue
		}
		// Without "mp" it is the entry before ours.
		if index, _ := n.Params.Get("index"); mp == "" || index == mp {
			if id, ok := sip.UserKey(n.URI); ok {
				return id, reason, true
			}
		}
	}
	return "", reason, true
}

// mailboxOf reads the target parameter: a URI, or a number alone.
func mailboxOf(target string) (string, error) {
	v, err := url.PathUnescape(target)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(v, "+") {
		v = "tel:" + v
	} else if !strings.Contains(v, ":") { // as in RFC 4458 §2: bob@example.com
		v = "sip:" + v
	}
	if k, ok := sip.UserKey(v); ok {
		return k, nil
	}
	return "", sip.ErrURI
}

// asserted is P-Asserted-Identity (TS 24.229 §5.7.1.4), a telephone number
// when it has one.
func asserted(m *sip.Message) (uri string) {
	list, _ := m.List("P-Asserted-Identity")
	for _, v := range list {
		n, err := sip.ParseNameAddr(v)
		if err != nil {
			continue
		}
		k, ok := sip.UserKey(n.URI)
		if ok && (uri == "" || strings.HasPrefix(k, "tel:") && !strings.HasPrefix(uri, "tel:")) {
			uri = k
		}
	}
	return uri
}

// withheld: the Privacy values that ask to withhold the identity: "id" (RFC
// 3325 §9.3), "user" and "header" (RFC 3323 §4.2), as TS 24.607 §4.3 uses them.
func withheld(m *sip.Message) bool {
	for v := range strings.SplitSeq(m.Get("Privacy"), ";") {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "id", "user", "header":
			return true
		}
	}
	return false
}

// Element is a server of the core: an address or a range, and its SIP port, or 0
// for any.
type Element struct {
	Net  netip.Prefix
	Port uint16
}

// parseElement reads an address, a range, or an address with a port.
func parseElement(v string) (Element, error) {
	if a, err := netip.ParseAddrPort(v); err == nil {
		if a.Port() == 0 {
			return Element{}, errors.New("port 0")
		}
		ip := a.Addr().Unmap()
		return Element{netip.PrefixFrom(ip, ip.BitLen()), a.Port()}, nil
	}
	p, err := config.ParsePrefix(v)
	return Element{Net: p}, err
}

// fromSCSCF reports whether a request comes from one of our S-CSCFs. Other
// servers of the core pass on what others wrote: an I-CSCF also takes requests from
// outside the trust domain (TS 24.229 §5.3.2.1), and P-Served-User and
// P-Asserted-Identity mean something only within it (§4.4). The S-CSCF writes
// P-Served-User itself (§5.4.3.2 step 5 b)).
//
// The port is the sent-by of the topmost Via, which the sender adds: over TCP the
// port a request comes from is any (RFC 3261 §18.1.1, §18.2.1).
func (s *Service) fromSCSCF(tx *txn.Server) bool {
	v, err := tx.Req.TopVia()
	if err != nil {
		return false
	}
	port := v.Port
	if port == 0 {
		port = 5060 // RFC 3261 §18.2.2
	}
	return slices.ContainsFunc(s.set.SCSCF, func(e Element) bool {
		return e.Net.Contains(tx.Src.Remote.Addr().Unmap()) && (e.Port == 0 || int(e.Port) == port)
	})
}

// ownPhone returns the user when the call comes from their own phone, or "".
//
// The proof is P-Served-User with sescase=orig and regstate=reg (RFC 5502
// §6): the user's S-CSCF adds it when it sends a registered user's own call here by an
// iFC (TS 24.229 §5.4.3.2 step 5 b)). P-Asserted-Identity alone is not
// enough by default: on a call from another network it is what that network says, so
// whoever can set a caller number there could open the mailbox of any user.
func (s *Service) ownPhone(tx *txn.Server) string {
	m := tx.Req
	if s.set.TrustAsserted {
		return asserted(m)
	}
	if !s.fromSCSCF(tx) {
		if m.Get("P-Served-User") != "" {
			s.log.Warn("voicemail: P-Served-User not from an S-CSCF; ignored", "remote", tx.Src.Remote, "call_id", m.Get("Call-ID"))
		}
		return ""
	}
	n, err := sip.ParseNameAddr(m.Get("P-Served-User"))
	if err != nil {
		return ""
	}
	sescase, _ := n.Params.Get("sescase")
	regstate, _ := n.Params.Get("regstate")
	if _, cdiv := n.Params.Get("orig-cdiv"); cdiv || !strings.EqualFold(sescase, "orig") || !strings.EqualFold(regstate, "reg") {
		return ""
	}
	id, _ := sip.UserKey(n.URI)
	return id
}

func pcvParam(v, name string) string {
	for p := range strings.SplitSeq(v, ";") {
		n, val, _ := strings.Cut(strings.TrimSpace(p), "=")
		if strings.EqualFold(strings.TrimSpace(n), name) {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

// ioiType3 is the value of an AS's IOI (TS 24.229 §4.5.4, §5.7.4).
func ioiType3(v string) string { return `"Type 3` + v + `"` }

// response is TS 24.229 §5.7.2: a response has the icid-value and orig-ioi of
// the request, and our type 3 term-ioi.
func (s *Service) response(req, r *sip.Message) {
	pcv := req.Get("P-Charging-Vector")
	icid := pcvParam(pcv, "icid-value")
	if s.set.IOI == "" || icid == "" {
		return
	}
	v := "icid-value=" + icid
	if orig := pcvParam(pcv, "orig-ioi"); orig != "" {
		v += ";orig-ioi=" + orig
	}
	r.Set("P-Charging-Vector", v+";term-ioi="+ioiType3(s.set.IOI))
}

// requests completes our requests in the dialog that in started: its
// icid-value and our type 3 orig-ioi (TS 24.229 §5.7.2).
func (s *Service) requests(in *sip.Message) func(*sip.Message) {
	icid := pcvParam(in.Get("P-Charging-Vector"), "icid-value")
	return func(m *sip.Message) {
		if s.set.IOI != "" && icid != "" {
			m.Set("P-Charging-Vector", "icid-value="+icid+";orig-ioi="+ioiType3(s.set.IOI))
		}
	}
}
