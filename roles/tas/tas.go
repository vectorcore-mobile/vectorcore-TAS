// Package tas is the telephony application server: it takes requests from the
// S-CSCF over ISC (TS 23.218; TS 24.229 §5.7).
//
// M0 (docs/plans/m0-m1.md): the TAS acts as a plain UAS. It answers OPTIONS
// and refuses every other request. No module runs yet.
package tas

import (
	"log/slog"
	"strings"
	"sync/atomic"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
)

// allow is the Allow header field value: the methods M0 supports.
// RFC 3261 §8.2.1 (in a 405) and §11.2 (in a 200 to OPTIONS).
const allow = "ACK, CANCEL, OPTIONS"

// known are the methods we recognise but do not support yet: RFC 3261 (INVITE,
// BYE, REGISTER), RFC 3262 (PRACK), RFC 3311 (UPDATE), RFC 6665 (SUBSCRIBE,
// NOTIFY), RFC 3428 (MESSAGE), RFC 3515 (REFER), RFC 3903 (PUBLISH), RFC 6086
// (INFO). They get 405; any other method gets 501.
var known = map[string]bool{"INVITE": true, "BYE": true, "REGISTER": true, "PRACK": true, "UPDATE": true,
	"SUBSCRIBE": true, "NOTIFY": true, "MESSAGE": true, "REFER": true, "PUBLISH": true, "INFO": true}

// Counters are totals since start.
type Counters struct {
	Requests atomic.Uint64 // requests other than ACK
	Options  atomic.Uint64 // OPTIONS answered with 200
	Rejected atomic.Uint64 // requests answered with an error
}

// TAS is the core above the transaction layer.
type TAS struct {
	Counters Counters

	log   *slog.Logger
	layer atomic.Pointer[txn.Layer]
}

// New makes a TAS. Attach must be called before requests arrive.
func New(log *slog.Logger) *TAS { return &TAS{log: log} }

// Attach gives the TAS its transaction layer.
func (t *TAS) Attach(l *txn.Layer) { t.layer.Store(l) }

// Request implements txn.Core.
func (t *TAS) Request(tx *txn.Server) {
	t.Counters.Requests.Add(1)
	m := tx.Req
	if m.Method == "CANCEL" {
		t.cancel(tx)
		return
	}
	// RFC 3261 §8.2.1 — method inspection comes before header inspection.
	if m.Method != "OPTIONS" {
		code := 405
		if !known[m.Method] {
			code = 501 // RFC 3261 §21.5.2: a method the server does not recognise
		}
		r := sip.NewResponse(m, code, tx.Tag)
		if code == 405 {
			r.Set("Allow", allow) // RFC 3261 §8.2.1: "MUST also add an Allow header field"
		}
		t.reject(tx, r)
		return
	}
	// RFC 3261 §8.2.2.3 — we support no extension: any option tag in Require
	// gets 420 with an Unsupported header field listing it.
	if req, _ := m.List("Require"); len(req) > 0 {
		r := sip.NewResponse(m, 420, tx.Tag)
		r.Set("Unsupported", strings.Join(req, ", "))
		t.reject(tx, r)
		return
	}
	// RFC 3261 §11.2 — a UAS answers OPTIONS as it would an INVITE: 200 here.
	// Allow, Accept, Accept-Encoding, Accept-Language and Supported "SHOULD"
	// be present.
	// OPEN: RFC 3261 §11.2 — Accept, Accept-Encoding, Accept-Language and
	// Supported depend on what the modules accept; M0 has no module, so only
	// Allow is sent. Fill them in with M1.
	r := sip.NewResponse(m, 200, tx.Tag)
	r.Set("Allow", allow)
	tx.Respond(r)
	t.Counters.Options.Add(1)
}

// cancel is RFC 3261 §9.2: 200 if the CANCEL matches a transaction, else 481.
// Every INVITE has already had its final response (405), so a matching CANCEL
// changes nothing else.
func (t *TAS) cancel(tx *txn.Server) {
	if l := t.layer.Load(); l != nil && l.FindInvite(tx.Req) != nil {
		tx.Reply(200)
		return
	}
	t.reject(tx, sip.NewResponse(tx.Req, 481, tx.Tag))
}

func (t *TAS) reject(tx *txn.Server, r *sip.Message) {
	t.Counters.Rejected.Add(1)
	t.log.Info("request refused", "method", tx.Req.Method, "code", r.StatusCode, "call_id", tx.Req.Get("Call-ID"))
	tx.Respond(r)
}

// ACK implements txn.Core: an ACK outside a transaction. M0 sends no 2xx to an
// INVITE, so there is no dialog it could belong to; it is dropped
// (RFC 3261 §17.2.1 does not answer ACK).
func (t *TAS) ACK(src transport.Source, m *sip.Message) {
	t.log.Debug("ACK dropped", "remote", src.Remote, "call_id", m.Get("Call-ID"))
}
