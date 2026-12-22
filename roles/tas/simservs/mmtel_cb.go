package simservs

import (
	"fmt"
	"strings"
)

// Communication barring in the MMTEL service data (TS 29.364 §7.2.11): one
// complete-communication-barring element holds both user parts,
// incoming-communication-barring and outgoing-communication-barring
// (TS 24.611 §4.9.2), then both operator parts (each only "authorized",
// §7.2.11.2.1). All four are required (complete-communication-barring-type,
// an xs:sequence), so a user part the user has not set is written as an empty
// element: active (TS 24.623 §6.2) with no rules, which bars nothing
// (TS 24.611 §4.9.1.3).
//
// Barring is set by the operator (web UI, API), not by phones over Ut
// (docs/plans/m2.4-barring.md decision 2): only Put takes it; Replace, the Ut
// path, refuses it and keeps what is stored, and UtView leaves it out.

const completeCB = "complete-communication-barring"

// cbParts are the user and operator elements, in schema order.
var cbParts = [2]struct{ user, operator string }{
	{"incoming-communication-barring", "operator-incoming-communication-barring"},
	{"outgoing-communication-barring", "operator-outgoing-communication-barring"},
}

// cbService places complete-communication-barring in tMMTelServicesType
// order (service.insert).
var cbService = service{complete: completeCB}

// BarringOperators are the operator parts of barring.
type BarringOperators struct {
	Incoming, Outgoing Operator
}

// Authorize says whether a user without an operator part for a service may
// use it: mmtel.cdiv.authorized_when_absent and
// mmtel.barring.authorized_when_absent (m2-sh decision 1a; m2.4 decision 7).
type Authorize struct {
	CDIV, Barring bool
}

// cbIndex is the index in cbParts of a barring user element, or -1.
func cbIndex(local string) int {
	for i, p := range cbParts {
		if p.user == local {
			return i
		}
	}
	return -1
}

// readCB reads the barring element of an MMTelServices document: the user
// parts to show (an empty one, as written for a part the user has not set,
// is left out) and the operator parts.
func readCB(root *span, b []byte) (parts [][]byte, ops BarringOperators, err error) {
	cc := root.child(NS, completeCB)
	if cc == nil {
		return nil, ops, nil
	}
	for i, p := range cbParts {
		if u := cc.child(NS, p.user); u != nil && !bare(u, b) {
			parts = append(parts, u.rawIn(b, map[string]string{"": NS}))
		}
		if o := cc.child(NS, p.operator); o != nil {
			op, err := readOperator(o.raw(b))
			if err != nil {
				return nil, ops, err
			}
			if i == 0 {
				ops.Incoming = op
			} else {
				ops.Outgoing = op
			}
		}
	}
	return parts, ops, nil
}

// bare: an element with no attributes besides namespace declarations and no
// content.
func bare(s *span, b []byte) bool {
	if len(s.children) != 0 {
		return false
	}
	n, err := parse(s.raw(b))
	if err != nil {
		return false
	}
	for _, a := range n.Attrs {
		if a.Name.Space != "xmlns" && !(a.Name.Space == "" && a.Name.Local == "xmlns") {
			return false
		}
	}
	return strings.TrimSpace(n.Text) == ""
}

// putCB writes the barring user parts given (user[i] nil: not in the
// document sent, kept as stored) into the MMTelServices document. A part
// whose operator part says authorized="false", or that has none while
// authorizeAbsent is false, gives ErrNotAuthorized. The element is written
// again whole, in schema order; stored parts are kept byte for byte.
func putCB(existing []byte, user [2]part, authorizeAbsent bool) ([]byte, error) {
	root, err := scan(existing)
	if err != nil {
		return nil, err
	}
	if err := checkMMTel(root); err != nil {
		return nil, err
	}
	cc := root.child(NS, completeCB)
	var users, ops [2]part
	for i, p := range cbParts {
		empty := func(name string) part {
			return func(dest map[string]string) []byte { return []byte(`<` + name + decl(dest, "", NS) + `/>`) }
		}(p.user)
		users[i], ops[i] = empty, nilOperatorOf(p.operator)
		var opSpan, userSpan *span
		if cc != nil {
			opSpan, userSpan = cc.child(NS, p.operator), cc.child(NS, p.user)
		}
		if userSpan != nil {
			users[i] = kept(userSpan, existing)
		}
		if opSpan != nil {
			ops[i] = kept(opSpan, existing)
		}
		if user[i] == nil {
			continue
		}
		if opSpan == nil && !authorizeAbsent {
			return nil, fmt.Errorf("%w: %s", ErrNotAuthorized, p.user)
		}
		if opSpan != nil {
			op, err := readOperator(opSpan.raw(existing))
			if err != nil {
				return nil, err
			}
			if !op.Authorized {
				return nil, fmt.Errorf("%w: %s", ErrNotAuthorized, p.user)
			}
		}
		users[i] = user[i]
	}
	whole := func(dest map[string]string) []byte {
		inner := within(dest, "", NS)
		var s strings.Builder
		s.WriteString(`<` + completeCB + decl(dest, "", NS) + `>`)
		for _, p := range []part{users[0], users[1], ops[0], ops[1]} {
			s.Write(p(inner))
		}
		s.WriteString(`</` + completeCB + `>`)
		return []byte(s.String())
	}
	if cc == nil {
		return cbService.insert(existing, root, whole(root.scope)), nil
	}
	return replace(existing, cc.start, cc.end, whole(root.scope)), nil
}

// nilOperatorOf is the nil, authorized operator part (m2-sh decision 8) of
// the operator element name (declared nillable="true", TS 29.364 §7.2.11.2.2).
func nilOperatorOf(name string) part {
	return func(dest map[string]string) []byte {
		return []byte(`<` + name + decl(dest, "", NS) + decl(dest, "xsi", NSXSI) + ` authorized="true" xsi:nil="true"/>`)
	}
}
