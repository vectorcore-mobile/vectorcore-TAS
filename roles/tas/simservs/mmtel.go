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
// Only communication diversion is read and written here: the one service the
// TAS implements (docs/plans/m2-sh.md decision 10). Everything else in the
// document is kept byte for byte.

// ServiceIndication is the Service-Indication of the MMTEL service data
// (TS 29.364 §7.2.0).
const ServiceIndication = "MMTEL-Services"

// NSXSI is the XML Schema instance namespace (xsi:nil).
const NSXSI = "http://www.w3.org/2001/XMLSchema-instance"

// Errors.
var (
	// ErrNotAuthorized: the operator has not authorized CDIV for the user, so
	// the user's settings are not stored (decision 8).
	ErrNotAuthorized = errors.New("simservs: communication diversion is not authorized for this user")
	// ErrOtherServices: a simservs document holds something other than
	// communication-diversion (decision 10).
	ErrOtherServices = errors.New("simservs: only communication-diversion can be stored for now")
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

// Operator is the operator part of CDIV, operator-communication-diversion
// (TS 29.364 §7.2.8.2).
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

// nilOperator is the operator part written for a user who has none
// (decision 8): authorized, with no per-user values. TS 29.364 §7.2.8.2.2
// requires its five children but declares the element nillable="true".
const nilOperator = `<operator-communication-diversion xmlns="` + NS + `" xmlns:xsi="` + NSXSI + `" authorized="true" xsi:nil="true"/>`

// MMTelCDIV is the communication diversion part of an MMTelServices document.
type MMTelCDIV struct {
	// Simservs is a simservs document (TS 24.623 §6.2) holding the user's
	// communication-diversion element; nil when the document has no CDIV.
	Simservs []byte
	Operator Operator
}

func checkMMTel(root *span) error {
	if !root.is(NS, "MMTelServices") {
		return errors.New("simservs: the root element is not MMTelServices in namespace " + NS)
	}
	return nil
}

// FromMMTel reads the CDIV part of an MMTelServices document.
func FromMMTel(b []byte) (MMTelCDIV, error) {
	root, err := scan(b)
	if err != nil {
		return MMTelCDIV{}, err
	}
	if err := checkMMTel(root); err != nil {
		return MMTelCDIV{}, err
	}
	cc := root.child(NS, completeCDIV)
	if cc == nil {
		return MMTelCDIV{}, nil
	}
	var out MMTelCDIV
	if op := cc.child(NS, "operator-communication-diversion"); op != nil {
		if out.Operator, err = readOperator(op.raw(b)); err != nil {
			return MMTelCDIV{}, err
		}
	}
	if cd := cc.child(NS, "communication-diversion"); cd != nil {
		out.Simservs = wrap(cd.raw(b))
	}
	return out, nil
}

func wrap(cd []byte) []byte {
	var s bytes.Buffer
	s.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<simservs xmlns="` + NS + `">`)
	s.Write(cd)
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
		return Operator{}, errors.New("simservs: operator-communication-diversion without the required authorized attribute")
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

// userCDIV takes the communication-diversion element out of a simservs
// document, checked, as a document of its own.
func userCDIV(simservs []byte) ([]byte, error) {
	if err := Check(simservs); err != nil {
		return nil, err
	}
	root, err := scan(simservs)
	if err != nil {
		return nil, err
	}
	var cd *span
	for _, c := range root.children {
		if !c.is(NS, "communication-diversion") || cd != nil {
			return nil, ErrOtherServices
		}
		cd = c
	}
	if cd == nil {
		return nil, errors.New("simservs: no communication-diversion element")
	}
	return cd.raw(simservs), nil
}

// PutCDIV returns the MMTelServices document with the user's CDIV settings
// from a simservs document. existing is the stored document, or nil.
// authorizeAbsent is mmtel.cdiv.authorized_when_absent (decision 1a): when the
// user has no operator part, a nil one is written (decision 8), or with false
// ErrNotAuthorized is returned. An operator part with authorized="false" also
// gives ErrNotAuthorized.
func PutCDIV(existing, simservs []byte, authorizeAbsent bool) ([]byte, error) {
	cd, err := userCDIV(simservs)
	if err != nil {
		return nil, err
	}
	complete := func(op []byte) []byte {
		return []byte(`<complete-communication-diversion xmlns="` + NS + `">` + string(cd) + string(op) + `</complete-communication-diversion>`)
	}
	if existing == nil {
		if !authorizeAbsent {
			return nil, ErrNotAuthorized
		}
		// No XML declaration: ServiceData is an element inside Sh-Data (TS
		// 29.328 Annex D, tRepositoryData), not a document of its own.
		return []byte(`<MMTelServices xmlns="` + NS + `">` +
			string(complete([]byte(nilOperator))) + `</MMTelServices>`), nil
	}
	root, err := scan(existing)
	if err != nil {
		return nil, err
	}
	if err := checkMMTel(root); err != nil {
		return nil, err
	}
	cc := root.child(NS, completeCDIV)
	if cc == nil {
		if !authorizeAbsent {
			return nil, ErrNotAuthorized
		}
		return insertCDIV(existing, root, complete([]byte(nilOperator))), nil
	}
	opSpan := cc.child(NS, "operator-communication-diversion")
	var op Operator
	if opSpan != nil {
		if op, err = readOperator(opSpan.raw(existing)); err != nil {
			return nil, err
		}
	}
	switch {
	case opSpan != nil && !op.Authorized, opSpan == nil && !authorizeAbsent:
		return nil, ErrNotAuthorized
	}
	if old := cc.child(NS, "communication-diversion"); old != nil {
		out := replace(existing, old.start, old.end, cd)
		if opSpan == nil {
			// The schema requires the operator part after the user part.
			at := old.start + len(cd)
			out = replace(out, at, at, []byte(nilOperator))
		}
		return out, nil
	}
	// No user part (not valid per §7.2.1): write the whole element again,
	// keeping the operator part as it is.
	opRaw := []byte(nilOperator)
	if opSpan != nil {
		opRaw = opSpan.raw(existing)
	}
	return replace(existing, cc.start, cc.end, complete(opRaw)), nil
}

// insertCDIV puts a new complete-communication-diversion element into the
// MMTelServices root: before the first child that comes after it in
// tMMTelServicesType (an xs:sequence), else last.
func insertCDIV(b []byte, root *span, what []byte) []byte {
	after := map[string]bool{}
	seen := false
	for _, n := range mmtelOrder {
		if seen {
			after[n] = true
		}
		seen = seen || n == completeCDIV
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
	empty := []byte(`<communication-diversion xmlns="` + NS + `"/>`)
	if old := cc.child(NS, "communication-diversion"); old != nil {
		if len(old.children) == 0 {
			// No rules and no timer: nothing of the user's to remove.
			return existing, false, nil
		}
		return replace(existing, old.start, old.end, empty), true, nil
	}
	// No user part (not valid per §7.2.1): write the element again with an
	// empty one, keeping the operator part.
	var opRaw []byte
	if o := cc.child(NS, "operator-communication-diversion"); o != nil {
		opRaw = o.raw(existing)
	}
	whole := `<complete-communication-diversion xmlns="` + NS + `">` + string(empty) + string(opRaw) + `</complete-communication-diversion>`
	return replace(existing, cc.start, cc.end, []byte(whole)), true, nil
}
