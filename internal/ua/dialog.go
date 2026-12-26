package ua

import (
	"errors"
	"slices"
	"strings"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
)

// Identity is how the agent appears in one dialog.
type Identity struct {
	Contact string // the whole Contact value, with its parameters
	// Request and Response, if set, change each message sent (header fields
	// that the network wants, for example). They run before Via is added.
	// Response also gets the request it answers.
	Request  func(m *sip.Message)
	Response func(req, r *sip.Message)
}

// dialog is RFC 3261 §12. It is used on its loop only.
type dialog struct {
	a      *Agent
	loop   *Loop
	id     Identity
	callID string
	local  string // From of our requests, with our tag
	remote string // To of our requests, with their tag
	target string
	routes []string
	cseq   uint32
	peer   uint32 // the highest CSeq of theirs
	peerAt uint64 // when it came (txn.Server.Arrival)
	hop    string // what dests was looked up for
	dests  []transport.Dest

	session *Session
	subs    []*Subscription
}

func (d *dialog) key() string { return d.callID + "\n" + tagOf(d.local) }

func (d *dialog) register() {
	d.a.mu.Lock()
	defer d.a.mu.Unlock()
	d.a.dialogs[d.key()] = d
}

// release forgets the dialog once nothing uses it (RFC 6665 §4.5.2, RFC 5057).
func (d *dialog) release() {
	if d.session != nil || len(d.subs) > 0 {
		return
	}
	d.a.mu.Lock()
	defer d.a.mu.Unlock()
	if d.a.dialogs[d.key()] == d {
		delete(d.a.dialogs, d.key())
	}
}

// contactURI returns the URI of the only Contact, or "".
func contactURI(m *sip.Message) string {
	list, err := m.List("Contact")
	if err != nil || len(list) != 1 {
		return ""
	}
	n, err := sip.ParseNameAddr(list[0])
	if err != nil {
		return ""
	}
	if _, err = sip.ParseURI(n.URI); err != nil {
		return ""
	}
	return n.URI
}

var errDialog = errors.New("ua: the request cannot make a dialog")

// answering makes the dialog of a received request (RFC 3261 §12.1.1).
func (a *Agent) answering(loop *Loop, tx *txn.Server, id Identity) (*dialog, error) {
	m := tx.Req
	n, _, err := m.CSeq()
	target := contactURI(m)
	if err != nil || target == "" || m.Get("Call-ID") == "" || tagOf(m.Get("From")) == "" {
		return nil, errDialog
	}
	routes, err := m.List("Record-Route")
	if err != nil {
		return nil, errDialog
	}
	return &dialog{a: a, loop: loop, id: id, callID: m.Get("Call-ID"), local: m.Get("To") + ";tag=" + tx.Tag,
		remote: m.Get("From"), target: target, routes: routes, peer: n, peerAt: tx.Arrival}, nil
}

// newRequest makes a request in the dialog (RFC 3261 §12.2.1.1).
func (d *dialog) newRequest(method string) *sip.Message {
	d.cseq++
	return d.build(method, d.cseq)
}

func (d *dialog) build(method string, cseq uint32) *sip.Message {
	m := &sip.Message{Method: method, RequestURI: d.target}
	routes := d.routes
	if len(routes) > 0 {
		if n, err := sip.ParseNameAddr(routes[0]); err == nil {
			if u, err := sip.ParseURI(n.URI); err == nil {
				if _, loose := u.Params.Get("lr"); !loose {
					m.RequestURI = n.URI
					routes = append(append([]string(nil), routes[1:]...), "<"+d.target+">")
				}
			}
		}
	}
	m.Set("Max-Forwards", "70")
	if len(routes) > 0 {
		m.SetList("Route", routes)
	}
	m.Set("From", d.local)
	m.Set("To", d.remote)
	m.Set("Call-ID", d.callID)
	m.Set("CSeq", itoa(cseq)+" "+method)
	return m
}

// allow is the Allow header field value.
func (d *dialog) allow() string {
	if d.session != nil {
		if _, ok := d.session.h.(InfoHandler); ok {
			return Allow + ", INFO"
		}
	}
	return Allow
}

// contact adds Contact, Allow and Supported.
func (d *dialog) contact(m *sip.Message) {
	m.Set("Contact", d.id.Contact)
	m.Set("Allow", d.allow())
	m.Set("Supported", strings.Join(supported, ", "))
}

// lookup finds where a request goes: its first Route, else its Request-URI
// (RFC 3261 §8.1.2). The answer is kept for the dialog, so that its requests
// stay in order. It blocks the loop, and nothing else, while DNS answers.
func (d *dialog) lookup(m *sip.Message) error {
	hop := m.RequestURI
	// With a strict router first, the Request-URI already names it.
	if routes, _ := m.List("Route"); len(routes) > 0 && hop == d.target {
		n, err := sip.ParseNameAddr(routes[0])
		if err != nil {
			return err
		}
		hop = n.URI
	}
	if hop == d.hop && len(d.dests) > 0 {
		return nil
	}
	u, err := sip.ParseURI(hop)
	if err != nil {
		return err
	}
	dests, err := d.a.cfg.Resolve(u)
	if err != nil {
		return err
	}
	if len(dests) == 0 {
		return errors.New("ua: next hop not found")
	}
	d.hop, d.dests = hop, dests
	return nil
}

// outgoing is a request being sent, to one address after the other.
type outgoing struct {
	d    *dialog
	m    *sip.Message // without Via
	cl   *txn.Client
	list []transport.Dest
	next int
	// got gets every response, nil when there was none. It runs on the loop.
	got func(o *outgoing, r *sip.Message)
	// done: the final response came, or none will (Loop.hold).
	done func()
}

func (o *outgoing) result(r *sip.Message) {
	o.got(o, r)
	if r == nil || r.StatusCode >= 200 {
		o.done()
	}
}

// send sends a request. got runs later, also when sending fails.
func (d *dialog) send(m *sip.Message, got func(o *outgoing, r *sip.Message)) *outgoing {
	if d.id.Request != nil {
		d.id.Request(m)
	}
	o := &outgoing{d: d, m: m, got: got, done: d.loop.hold()}
	if err := d.lookup(m); err != nil {
		d.a.log.Warn("request not sent", "method", m.Method, "call_id", d.callID, "err", err)
		d.loop.Post(func() { o.result(nil) })
		return o
	}
	o.list = d.dests
	o.try()
	return o
}

// try sends to the next address (RFC 3263 §4.3). It reports false when none is left.
func (o *outgoing) try() bool {
	d := o.d
	if o.next >= len(o.list) {
		return false
	}
	dest := o.list[o.next]
	o.next++
	m := o.m.Clone()
	m.Prepend("Via", d.a.layer.Via(dest, sip.NewBranch()).String())
	failed := func(err error) {
		d.a.log.Info("no response", "method", m.Method, "to", dest.Addr, "call_id", d.callID, "err", err)
		if !o.try() {
			o.result(nil)
		}
	}
	cl, err := d.a.layer.Send(m, dest, d.a.cfg.Timers, txn.Callbacks{
		Response: func(r *sip.Message) {
			d.loop.Post(func() {
				if r.StatusCode == 503 && o.try() {
					return
				}
				if len(d.dests) > 1 && slices.Contains(d.dests, dest) {
					// The rest of the dialog, the ACK included, goes where
					// there was an answer.
					rest := slices.DeleteFunc(slices.Clone(d.dests), func(x transport.Dest) bool { return x == dest })
					d.dests = append([]transport.Dest{dest}, rest...)
				}
				o.result(r)
			})
		},
		Failed: func(err error) { d.loop.Post(func() { failed(err) }) },
	})
	if err != nil {
		d.loop.Post(func() { failed(err) })
		return true
	}
	o.cl = cl
	return true
}

// ack sends an ACK for a 2xx (RFC 3261 §13.2.2.4). It has no transaction.
func (d *dialog) ack(cseq uint32, sdp []byte) *sip.Message {
	m := d.build("ACK", cseq)
	if d.id.Request != nil {
		d.id.Request(m)
	}
	setBody(m, "application/sdp", sdp)
	d.sendACK(m)
	return m
}

func (d *dialog) sendACK(m *sip.Message) {
	if err := d.lookup(m); err != nil {
		d.a.log.Warn("ACK not sent", "call_id", d.callID, "err", err)
		return
	}
	m = m.Clone()
	m.Prepend("Via", d.a.layer.Via(d.dests[0], sip.NewBranch()).String())
	d.a.wire.Send(d.dests[0], m.Bytes(), func(err error) {
		d.a.log.Info("ACK not sent", "call_id", d.callID, "err", err)
	})
}

// response makes a response to a request in the dialog, or that starts it.
func (d *dialog) response(tx *txn.Server, code int) *sip.Message {
	r := sip.NewResponse(tx.Req, code, tx.Tag)
	if code < 300 {
		for _, h := range tx.Req.Headers { // RFC 3261 §12.1.1
			if strings.EqualFold(h.Name, "Record-Route") && tagOf(tx.Req.Get("To")) == "" {
				r.Add("Record-Route", h.Value)
			}
		}
	}
	return r
}

func (d *dialog) respond(tx *txn.Server, r *sip.Message) {
	if d.id.Response != nil {
		d.id.Response(tx.Req, r)
	}
	tx.Respond(r)
}

func (d *dialog) reply(tx *txn.Server, code int) { d.respond(tx, d.response(tx, code)) }

// request is a request received in the dialog (RFC 3261 §12.2.2).
func (d *dialog) request(tx *txn.Server) {
	m := tx.Req
	n, _, err := m.CSeq()
	if err != nil {
		d.reply(tx, 400)
		return
	}
	// The peer of a call we made is known from its first response on.
	if tag := tagOf(d.remote); tag != "" && tag != tagOf(m.Get("From")) || d.session == nil && len(d.subs) == 0 {
		d.reply(tx, 481)
		return
	}
	if d.peer != 0 && n < d.peer && tx.Arrival > d.peerAt {
		d.reply(tx, 500)
		return
	}
	if n >= d.peer {
		d.peer, d.peerAt = n, tx.Arrival
	}
	if list := Unsupported(m); len(list) > 0 {
		r := d.response(tx, 420)
		r.SetList("Unsupported", list)
		d.respond(tx, r)
		return
	}
	switch m.Method {
	case "INVITE", "UPDATE", "BYE":
		if d.session == nil {
			d.reply(tx, 481)
			return
		}
	}
	switch m.Method {
	case "INVITE", "UPDATE", "SUBSCRIBE", "REFER": // target refresh requests
		if t := contactURI(m); t != "" {
			d.target = t
		}
	}
	switch m.Method {
	case "INVITE":
		d.session.reinvite(tx)
	case "UPDATE":
		d.session.update(tx)
	case "BYE":
		d.reply(tx, 200)
		d.session.ended("the other side hung up", 0)
	case "OPTIONS":
		r := d.response(tx, 200)
		d.contact(r)
		d.respond(tx, r)
	case "SUBSCRIBE":
		d.subscribe(tx)
	case "REFER":
		if d.session == nil {
			d.reply(tx, 481)
			return
		}
		d.session.h.Refer(&Referral{Msg: m, tx: tx, d: d})
	case "INFO":
		if d.session != nil {
			if h, ok := d.session.h.(InfoHandler); ok {
				code, packages := h.Info(d.session, m)
				r := d.response(tx, code)
				if code == 469 {
					r.Set("Recv-Info", packages)
				}
				d.respond(tx, r)
				return
			}
		}
		fallthrough
	default:
		r := d.response(tx, 405)
		r.Set("Allow", d.allow())
		d.respond(tx, r)
	}
}
