package simservs

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
)

// The MMTEL service data in the HSS (TS 29.364 V17.0.0): one MMTelServices
// element under Service-Indication "MMTEL-Services" (§7.2.0, §7.2.1). Each
// service is a complete-<service> element with the user part (the simservs
// element of the service) and the operator part (operator-<service>).
//
// Read and written here: communication diversion and communication barring
// (mmtel_cb.go), the services the TAS implements, and communication waiting
// and OIR, which phones set over XCAP and the TAS keeps without effect
// (docs/plans/m2.2-xcap.md decision 3, replacing m2-sh decision 10).
// Everything else in the document is kept byte for byte.

// ServiceIndication is the Service-Indication of the MMTEL service data
// (TS 29.364 §7.2.0).
const ServiceIndication = "MMTEL-Services"

// NSXSI is the XML Schema instance namespace (xsi:nil).
const NSXSI = "http://www.w3.org/2001/XMLSchema-instance"

// Errors.
var (
	// ErrNotAuthorized: the operator has not authorized the service for the
	// user, so the user's settings for it are not stored (m2-sh decision 8;
	// TS 24.623 §5.3.2.4).
	ErrNotAuthorized = errors.New("simservs: the operator has not authorized this service for this user")
	// ErrOtherServices: a simservs document holds a service the TAS does not
	// store (m2.2-xcap decision 3).
	ErrOtherServices = errors.New("simservs: only communication-diversion, communication-waiting and originating-identity-presentation-restriction can be stored")
	// ErrCannotRemove: the user's settings for a service the operator has
	// provisioned (an operator part the TAS did not write) cannot be
	// removed, only changed.
	ErrCannotRemove = errors.New("simservs: the operator has provisioned this service; its settings can be changed, not removed")
)

// mmtelOrder is the order of the complete-<service> elements in
// tMMTelServicesType (TS 29.364 §7.2.1), an xs:sequence.
var mmtelOrder = []string{
	"complete-originating-identity-presentation",
	"complete-originating-identity-restriction",
	"complete-terminating-identity-presentation",
	"complete-terminating-identity-restriction",
	"complete-malicious-communication-identification",
	"complete-communication-diversion",
	"complete-communication-waiting",
	"complete-communication-hold",
	"complete-communication-barring",
	"complete-completion-of-communication-busy-subscriber",
	"complete-completion-of-communication-no-reply",
	"complete-message-waiting-indication",
	"complete-conference",
	"complete-advice-of-charge",
	"complete-explicit-communication-transfer",
	"complete-customized-alerting-tone",
	"complete-flexible-alerting",
}

const completeCDIV = "complete-communication-diversion"

// service is one MMTel service the TAS stores: its element in the simservs
// document (the user part) and in MMTelServices (TS 29.364 §7.2.1).
type service struct {
	user, operator, complete string
	// cdiv: authorization when there is no operator part follows
	// mmtel.cdiv.authorized_when_absent (m2-sh decision 1a). The others are
	// kept without effect, so a missing operator part is written as the nil,
	// authorized one (m2.2-xcap decision 3).
	cdiv bool
}

// services the TAS stores, in tMMTelServicesType order. The user parts:
// TS 24.607 §4.10.2, TS 24.604 §4.9.2, TS 24.615 §4.8.3; the complete and
// operator elements: TS 29.364 §7.2.3, §7.2.8, §7.2.9.
var services = []service{
	{"originating-identity-presentation-restriction", "operator-originating-identity-presentation-restriction",
		"complete-originating-identity-restriction", false},
	{"communication-diversion", "operator-communication-diversion", completeCDIV, true},
	{"communication-waiting", "operator-communication-waiting", "complete-communication-waiting", false},
}

func serviceOf(user string) (service, bool) {
	for _, v := range services {
		if v.user == user {
			return v, true
		}
	}
	return service{}, false
}

var cdivService, _ = serviceOf("communication-diversion")

// Operator is the operator part of a service (TS 29.364 §7.2): for CDIV,
// operator-communication-diversion (§7.2.8.2), the one whose values are read.
type Operator struct {
	Present    bool // the element is there
	Authorized bool // §7.2.8.2.1: CDIV "is authorized … by setting the 'authorized' attribute … to 'true'"
	Nil        bool // xsi:nil="true": no per-user values (decision 8)
	// The per-user values the TAS uses (decision 1b); 0 when absent.
	MaxDiversions int // total-number-of-diversions-for-each-communication
	NoReplyTimer  int // communication-forwarding-on-no-reply-timer, seconds (0..180)
	// OPEN: TS 29.364 §7.2.8.2 — cdiv-indication-timer and the two retention
	// options are kept in the document but not used by the TAS yet.
}

// tasWritten is the operator part the TAS writes itself (decision 8).
func (o Operator) tasWritten() bool { return o.Present && o.Authorized && o.Nil }

// part is an element the TAS writes, for a place in a document where the
// namespaces of dest are in scope: it declares only what dest lacks, so the
// stored document does not repeat declarations on every element.
type part func(dest map[string]string) []byte

// decl is the declaration of prefix p ("" the default) as uri, or "" when
// dest already makes it.
func decl(dest map[string]string, p, uri string) string {
	if u, ok := dest[p]; ok && u == uri {
		return ""
	}
	name := "xmlns"
	if p != "" {
		name += ":" + p
	}
	return " " + name + `="` + uri + `"`
}

// within is dest with p bound to uri.
func within(dest map[string]string, p, uri string) map[string]string {
	out := map[string]string{p: uri}
	for k, v := range dest {
		if k != p {
			out[k] = v
		}
	}
	return out
}

// nilOperator is the operator part written for a user who has none
// (m2-sh decision 8): authorized, with no per-user values. TS 29.364
// §7.2.8.2.2 requires the five children of operator-communication-diversion,
// §7.2.3.2.2 and §7.2.9.2.2 those of the OIR and CW ones, but each element is
// declared nillable="true".
func (v service) nilOperator(dest map[string]string) []byte {
	return []byte(`<` + v.operator + decl(dest, "", NS) + decl(dest, "xsi", NSXSI) +
		` authorized="true" xsi:nil="true"/>`)
}

// completeIn is the service's complete-<service> element holding the user
// part and the operator part.
func (v service) completeIn(dest map[string]string, user, op part) []byte {
	inner := within(dest, "", NS)
	return []byte(`<` + v.complete + decl(dest, "", NS) + `>` + string(user(inner)) + string(op(inner)) +
		`</` + v.complete + `>`)
}

// kept is an element of an existing document, written again elsewhere.
func kept(s *span, b []byte) part {
	return func(dest map[string]string) []byte { return s.rawIn(b, dest) }
}

// MMTel is what the TAS reads from an MMTelServices document.
type MMTel struct {
	// Simservs is a simservs document (TS 24.623 §6.2) holding the user parts
	// of the services the TAS stores; nil when the document has none.
	Simservs []byte
	// Operator is the operator part of communication diversion.
	Operator Operator
	// Barring are the operator parts of communication barring.
	Barring BarringOperators
	// CWNotifyCaller is the operator part's option "calling user receives
	// notification that his call is waiting" (TS 29.364 §7.2.9.2.2;
	// TS 24.615 §4.3.1); nil when the document does not say.
	CWNotifyCaller *bool
}

func checkMMTel(root *span) error {
	if !root.is(NS, "MMTelServices") {
		return errors.New("simservs: the root element is not MMTelServices in namespace " + NS)
	}
	return nil
}

// FromMMTel reads the services the TAS stores from an MMTelServices
// document.
func FromMMTel(b []byte) (MMTel, error) {
	root, err := scan(b)
	if err != nil {
		return MMTel{}, err
	}
	if err := checkMMTel(root); err != nil {
		return MMTel{}, err
	}
	var out MMTel
	var parts [][]byte
	for _, v := range services {
		cc := root.child(NS, v.complete)
		if cc == nil {
			continue
		}
		if op := cc.child(NS, v.operator); op != nil && v.cdiv {
			if out.Operator, err = readOperator(op.raw(b)); err != nil {
				return MMTel{}, err
			}
		}
		if op := cc.child(NS, v.operator); op != nil && v.user == "communication-waiting" {
			if out.CWNotifyCaller, err = readCWNotify(op.raw(b)); err != nil {
				return MMTel{}, err
			}
		}
		if u := cc.child(NS, v.user); u != nil {
			// wrap's root declares the simservs namespace, so the element
			// need not: a document read, edited and saved again stays as it
			// was.
			parts = append(parts, u.rawIn(b, map[string]string{"": NS}))
		}
	}
	cb, ops, err := readCB(root, b)
	if err != nil {
		return MMTel{}, err
	}
	out.Barring = ops
	if parts = append(parts, cb...); parts != nil {
		out.Simservs = wrap(parts...)
	}
	return out, nil
}

func wrap(parts ...[]byte) []byte {
	var s bytes.Buffer
	s.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<simservs xmlns="` + NS + `">`)
	for _, p := range parts {
		s.Write(p)
	}
	s.WriteString(`</simservs>`)
	return s.Bytes()
}

func readOperator(b []byte) (Operator, error) {
	n, err := parse(b)
	if err != nil {
		return Operator{}, err
	}
	o := Operator{Present: true}
	v, ok := n.attr("authorized")
	if !ok {
		return Operator{}, errors.New("simservs: " + n.XMLName.Local + " without the required authorized attribute")
	}
	if o.Authorized, err = xsBoolean(v); err != nil {
		return Operator{}, err
	}
	for _, a := range n.Attrs {
		if a.Name.Space == NSXSI && a.Name.Local == "nil" {
			if o.Nil, err = xsBoolean(a.Value); err != nil {
				return Operator{}, err
			}
		}
	}
	if c := n.child(NS, "total-number-of-diversions-for-each-communication"); c != nil {
		if o.MaxDiversions, err = atoi(c.Text); err != nil || o.MaxDiversions < 0 {
			return Operator{}, fmt.Errorf("simservs: total-number-of-diversions-for-each-communication %q", strings.TrimSpace(c.Text))
		}
	}
	if c := n.child(NS, "communication-forwarding-on-no-reply-timer"); c != nil {
		// §7.2.8.2.2: minInclusive 0, maxInclusive 180.
		if o.NoReplyTimer, err = atoi(c.Text); err != nil || o.NoReplyTimer < 0 || o.NoReplyTimer > 180 {
			return Operator{}, fmt.Errorf("simservs: communication-forwarding-on-no-reply-timer %q", strings.TrimSpace(c.Text))
		}
	}
	return o, nil
}

// readCWNotify reads operator-communication-waiting (TS 29.364 §7.2.9.2.2);
// nil when it has no value, as in the nil part the TAS writes.
func readCWNotify(b []byte) (*bool, error) {
	n, err := parse(b)
	if err != nil {
		return nil, err
	}
	c := n.child(NS, "calling-user-receives-notification-his-call-is-waiting")
	if c == nil {
		return nil, nil
	}
	if strings.TrimSpace(c.Text) == "" {
		v := false // an empty element has its schema default, "false"
		return &v, nil
	}
	v, err := xsBoolean(c.Text)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// userParts takes the services' elements out of a simservs document, checked,
// in document order; with barring, the two barring elements too (cb[i] for
// cbParts[i], nil when absent). Without barring a barring element gives
// ErrOtherServices (the Ut path, m2.4 decision 2). A document without any
// service is allowed.
func userParts(simservs []byte, barring bool) (svcs []service, parts []part, cb [2]part, err error) {
	if err := Check(simservs); err != nil {
		return nil, nil, cb, err
	}
	root, err := scan(simservs)
	if err != nil {
		return nil, nil, cb, err
	}
	seen := map[string]bool{}
	for _, c := range root.children {
		if seen[c.space+" "+c.local] {
			return nil, nil, cb, errors.New("simservs: more than one " + c.local + " element")
		}
		seen[c.space+" "+c.local] = true
		if i := cbIndex(c.local); barring && i >= 0 && c.space == NS {
			cb[i] = kept(c, simservs)
			continue
		}
		v, ok := serviceOf(c.local)
		if !ok || c.space != NS {
			return nil, nil, cb, fmt.Errorf("%w (not %s)", ErrOtherServices, c.local)
		}
		svcs, parts = append(svcs, v), append(parts, kept(c, simservs))
	}
	return svcs, parts, cb, nil
}

// Put returns the MMTelServices document with the user's settings from a
// simservs document: each service element in it replaces the stored one;
// services it does not hold are kept. existing is the stored document, or nil.
//
// For CDIV and barring, a.CDIV and a.Barring are mmtel.cdiv and
// mmtel.barring.authorized_when_absent (m2-sh decision 1a, m2.4 decision 7):
// when the user has no operator part, a nil one is written (decision 8), or
// with false ErrNotAuthorized is returned. CW and OIR always get the nil one
// (m2.2-xcap decision 3). An operator part with authorized="false" gives
// ErrNotAuthorized for any service. This is the operator's path (web UI,
// API), the only one that takes barring.
func Put(existing, simservs []byte, a Authorize) ([]byte, error) {
	svcs, parts, cb, err := userParts(simservs, true)
	if err != nil {
		return nil, err
	}
	if svcs == nil && cb[0] == nil && cb[1] == nil {
		return nil, errors.New("simservs: no service element")
	}
	// No XML declaration: ServiceData is an element inside Sh-Data (TS 29.328
	// Annex D, tRepositoryData), not a document of its own.
	out := []byte(`<MMTelServices xmlns="` + NS + `"/>`)
	if existing != nil {
		out = existing
	}
	for i, v := range svcs {
		if out, err = v.put(out, parts[i], a.CDIV || !v.cdiv); err != nil {
			return nil, err
		}
	}
	if cb[0] != nil || cb[1] != nil {
		if out, err = putCB(out, cb, a.Barring); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Replace returns the MMTelServices document after a change made over Ut,
// where the simservs document is the whole of the user's settings: each
// service element in it is written as by Put, and a service the TAS stores
// that it no longer holds is removed. A removed service whose operator part
// is the one the TAS wrote (m2-sh decision 8) goes with it; CDIV with an
// operator part of the operator's keeps it and an empty user part (as
// DeleteCDIV); CW or OIR with one gives ErrCannotRemove.
// OPEN: TS 29.364 §7.2.3.1, §7.2.9.1 — whether the user part of an operator
// provisioned CW or OIR may be absent was not checked; until then it is not
// removed.
//
// It returns nil when no data is left (remove the data, or with existing nil
// nothing to write).
func Replace(existing, simservs []byte, authorizeAbsent bool) ([]byte, error) {
	svcs, parts, _, err := userParts(simservs, false)
	if err != nil {
		return nil, err
	}
	if existing == nil && svcs == nil {
		return nil, nil
	}
	out := []byte(`<MMTelServices xmlns="` + NS + `"/>`)
	if existing != nil {
		out = existing
	}
	present := map[string]bool{}
	for i, v := range svcs {
		present[v.user] = true
		if out, err = v.put(out, parts[i], authorizeAbsent || !v.cdiv); err != nil {
			return nil, err
		}
	}
	for _, v := range services {
		if !present[v.user] {
			if out, err = v.remove(out); err != nil {
				return nil, err
			}
		}
	}
	root, err := scan(out)
	if err != nil {
		return nil, err
	}
	if len(root.children) == 0 {
		return nil, nil
	}
	return out, nil
}

// remove takes the user's settings for the service out of the document
// (see Replace).
func (v service) remove(b []byte) ([]byte, error) {
	root, err := scan(b)
	if err != nil {
		return nil, err
	}
	if err := checkMMTel(root); err != nil {
		return nil, err
	}
	cc := root.child(NS, v.complete)
	if cc == nil {
		return b, nil
	}
	user := cc.child(NS, v.user)
	if user == nil {
		return b, nil
	}
	opSpan := cc.child(NS, v.operator)
	var op Operator
	if opSpan != nil {
		if op, err = readOperator(opSpan.raw(b)); err != nil {
			return nil, err
		}
	}
	switch {
	case opSpan == nil || op.tasWritten():
		return replace(b, cc.start, cc.end, nil), nil
	case v.cdiv:
		if len(user.children) == 0 {
			return b, nil
		}
		return replace(b, user.start, user.end, []byte(`<`+v.user+decl(cc.scope, "", NS)+`/>`)), nil
	}
	return nil, fmt.Errorf("%w: %s", ErrCannotRemove, v.user)
}

// put writes one service's user part into the document.
func (v service) put(existing []byte, user part, authorizeAbsent bool) ([]byte, error) {
	root, err := scan(existing)
	if err != nil {
		return nil, err
	}
	if err := checkMMTel(root); err != nil {
		return nil, err
	}
	cc := root.child(NS, v.complete)
	if cc == nil {
		if !authorizeAbsent {
			return nil, fmt.Errorf("%w: %s", ErrNotAuthorized, v.user)
		}
		return v.insert(existing, root, v.completeIn(root.scope, user, v.nilOperator)), nil
	}
	opSpan := cc.child(NS, v.operator)
	var op Operator
	if opSpan != nil {
		if op, err = readOperator(opSpan.raw(existing)); err != nil {
			return nil, err
		}
	}
	switch {
	case opSpan != nil && !op.Authorized, opSpan == nil && !authorizeAbsent:
		return nil, fmt.Errorf("%w: %s", ErrNotAuthorized, v.user)
	}
	if old := cc.child(NS, v.user); old != nil {
		mine := user(cc.scope)
		out := replace(existing, old.start, old.end, mine)
		if opSpan == nil {
			// The schema requires the operator part after the user part.
			at := old.start + len(mine)
			out = replace(out, at, at, v.nilOperator(cc.scope))
		}
		return out, nil
	}
	// No user part (not valid per §7.2.1): write the whole element again,
	// keeping the operator part as it is.
	op2 := part(v.nilOperator)
	if opSpan != nil {
		op2 = kept(opSpan, existing)
	}
	return replace(existing, cc.start, cc.end, v.completeIn(root.scope, user, op2)), nil
}

// insert puts a new complete-<service> element into the MMTelServices root:
// before the first child that comes after it in tMMTelServicesType (an
// xs:sequence), else last.
func (v service) insert(b []byte, root *span, what []byte) []byte {
	after := map[string]bool{}
	seen := false
	for _, n := range mmtelOrder {
		if seen {
			after[n] = true
		}
		seen = seen || n == v.complete
	}
	for _, c := range root.children {
		if c.space == NS && after[c.local] {
			return replace(b, c.start, c.start, what)
		}
	}
	if root.open == root.end {
		// An empty root, <MMTelServices …/>: give it content and an end tag.
		tag := b[root.start:root.open]
		open := append(append([]byte{}, tag[:len(tag)-2]...), '>')
		end := "</" + qname(root.name) + ">"
		return replace(b, root.start, root.end, append(append(open, what...), end...))
	}
	at := bytes.LastIndex(b[:root.end], []byte("</"))
	return replace(b, at, at, what)
}

func qname(n xml.Name) string {
	if n.Space == "" {
		return n.Local
	}
	return n.Space + ":" + n.Local
}

// DeleteCDIV removes the user's CDIV settings (decision 9): the user part
// becomes an empty communication-diversion element and the operator part
// stays. When the document then holds nothing but what the TAS wrote (one
// complete-communication-diversion with the nil operator part of decision 8),
// it returns nil: remove the data. changed is false when there was nothing to
// remove.
func DeleteCDIV(existing []byte) (out []byte, changed bool, err error) {
	root, err := scan(existing)
	if err != nil {
		return nil, false, err
	}
	if err := checkMMTel(root); err != nil {
		return nil, false, err
	}
	cc := root.child(NS, completeCDIV)
	if cc == nil {
		return existing, false, nil
	}
	var op Operator
	if o := cc.child(NS, "operator-communication-diversion"); o != nil {
		if op, err = readOperator(o.raw(existing)); err != nil {
			return nil, false, err
		}
	}
	if len(root.children) == 1 && op.tasWritten() {
		return nil, true, nil
	}
	empty := func(dest map[string]string) []byte {
		return []byte(`<communication-diversion` + decl(dest, "", NS) + `/>`)
	}
	if old := cc.child(NS, "communication-diversion"); old != nil {
		if len(old.children) == 0 {
			// No rules and no timer: nothing of the user's to remove.
			return existing, false, nil
		}
		return replace(existing, old.start, old.end, empty(cc.scope)), true, nil
	}
	// No user part (not valid per §7.2.1): write the element again with an
	// empty one, keeping the operator part.
	op2 := func(map[string]string) []byte { return nil }
	if o := cc.child(NS, "operator-communication-diversion"); o != nil {
		op2 = kept(o, existing)
	}
	return replace(existing, cc.start, cc.end, cdivService.completeIn(root.scope, empty, op2)), true, nil
}
