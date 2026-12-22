package simservs

import (
	"encoding/xml"
	"errors"
	"fmt"
	"strings"

	"vectorcore-tas/internal/xcap"
)

// AUID is the simservs XCAP application usage (TS 24.623 §6.2), and
// MIMEType the MIME type of its documents (TS 24.623 §6.2, Annex C).
const (
	AUID     = "simservs.ngn.etsi.org"
	MIMEType = "application/vnd.etsi.simservs+xml"
)

// startingRules are the rules put into the document the UE sees over Ut
// when the user has no rule for that service: GSMA IR.92 17.0 §2.3.2 Note 3
// "For each supplementary service that is provisioned for the user, the home
// operator needs to provide the matching <rule> element in the initial XML
// document", one per CDIV condition of IR.92 Table 2.2 the TAS serves, each
// deactivated (§2.3.2: deactivation is the rule-deactivated condition) with
// an empty target (§2.3.8: "the CDIV service is not registered").
//
// The ids are the server's choice (RFC 4745 §7: unique within the rule
// set; IR.92 matches rules by their conditions, §2.3.2): the service
// abbreviations of IR.92 §1.4, the ones the iPhone was seen to use for CFU
// (temp/xcap/XCAP-03.pcap frame 97, rule[@id="CFU"]).
var startingRules = []struct{ id, cond string }{
	{"CFU", ""},
	{"CFB", "busy"},
	{"CFNR", "no-answer"},
	{"CFNRc", "not-reachable"},
	{"CFNL", "not-registered"},
}

func startingRule(id, cond string) string {
	c := ""
	if cond != "" {
		c = "<" + cond + "/>"
	}
	return `<cp:rule xmlns="` + NS + `" xmlns:cp="` + NSCP + `" id="` + id + `"><cp:conditions>` + c +
		`<rule-deactivated/></cp:conditions><cp:actions><forward-to><target/></forward-to></cp:actions></cp:rule>`
}

// conditionKinds is the rule's conditions other than rule-deactivated,
// for IR.92 §2.3.2's matching ("with exception of the <rule-deactivated>
// condition").
func (r *Rule) conditionKinds() []string {
	var out []string
	for _, c := range r.conds {
		if c.kind != "rule-deactivated" {
			out = append(out, c.kind)
		}
	}
	return out
}

// isStarting reports whether r is a starting rule as the TAS wrote it: its
// id and condition, deactivated, an empty target and nothing else.
func (r *Rule) isStarting() bool {
	for _, s := range startingRules {
		if r.ID != s.id {
			continue
		}
		k := r.conditionKinds()
		want := 0
		if s.cond != "" {
			want = 1
		}
		return len(k) == want && (want == 0 || k[0] == s.cond) && len(r.conds) == want+1 &&
			r.Forward != nil && *r.Forward == ForwardTo{NotifyCaller: true}
	}
	return false
}

var (
	selCDIV    = &xcap.Selector{Steps: []xcap.Step{{Name: nsName(NS, "simservs")}, {Name: nsName(NS, "communication-diversion")}}}
	selRuleset = &xcap.Selector{Steps: append(append([]xcap.Step{}, selCDIV.Steps...), xcap.Step{Name: nsName(NSCP, "ruleset")})}
)

func nsName(space, local string) xml.Name { return xml.Name{Space: space, Local: local} }

func selRule(id string) *xcap.Selector {
	return &xcap.Selector{Steps: append(append([]xcap.Step{}, selRuleset.Steps...),
		xcap.Step{Name: nsName(NSCP, "rule"), Attr: &xcap.AttrTest{Name: xml.Name{Local: "id"}, Value: id}})}
}

// emptyDocument is the document of a user with no settings.
const emptyDocument = `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<simservs xmlns="` + NS + `"/>`

// UtView is the simservs document the UE sees over Ut: the user's stored
// document (nil: none) with the starting rules added for every CDIV service
// that has no matching rule. A communication-diversion element and rule
// set are made for them when the user has none.
func UtView(stored []byte) ([]byte, error) {
	doc := stored
	if doc == nil {
		doc = []byte(emptyDocument)
	}
	cd, err := ParseCDIV(doc)
	if err != nil {
		return nil, err
	}
	var add []string
	for _, s := range startingRules {
		if !hasMatching(cd, s.id, s.cond) {
			add = append(add, s.id)
		}
	}
	if len(add) == 0 {
		return doc, nil
	}
	if cd == nil {
		if doc, err = xcap.Put(doc, selCDIV, []byte(`<communication-diversion xmlns="`+NS+`"/>`)); err != nil {
			return nil, fmt.Errorf("simservs: starting rules: %w", err)
		}
	}
	if _, _, err := xcap.Get(doc, selRuleset); errors.Is(err, xcap.ErrNoMatch) {
		// TS 24.604 §4.9.2: NoReplyTimer, then the rule set: inserted last.
		if doc, err = xcap.Put(doc, selRuleset, []byte(`<cp:ruleset xmlns:cp="`+NSCP+`"/>`)); err != nil {
			return nil, fmt.Errorf("simservs: starting rules: %w", err)
		}
	}
	for _, s := range startingRules {
		for _, id := range add {
			if id == s.id {
				if doc, err = xcap.Put(doc, selRule(s.id), []byte(startingRule(s.id, s.cond))); err != nil {
					return nil, fmt.Errorf("simservs: starting rule %s: %w", s.id, err)
				}
			}
		}
	}
	return doc, nil
}

// hasMatching reports whether the user has a rule matching the service
// (IR.92 §2.3.2: the same conditions apart from rule-deactivated; for CFU,
// which requires none, no other condition), or a rule with its id, which a
// starting rule cannot then take (RFC 4745 §7: ids are unique).
func hasMatching(cd *CDIV, id, cond string) bool {
	if cd == nil {
		return false
	}
	for i := range cd.Rules {
		r := &cd.Rules[i]
		k := r.conditionKinds()
		if r.ID == id || (cond == "" && len(k) == 0) || (len(k) == 1 && k[0] == cond) {
			return true
		}
	}
	return false
}

// FromUtView is UtView undone: the starting rules still as the TAS wrote
// them are removed, then a rule set left empty, then a
// communication-diversion element left with nothing in it. What is left is
// stored; a document with no service element means no settings.
func FromUtView(view []byte) ([]byte, error) {
	cd, err := ParseCDIV(view)
	if err != nil {
		return nil, err
	}
	if cd == nil {
		return view, nil
	}
	doc := view
	for i := range cd.Rules {
		if r := &cd.Rules[i]; r.isStarting() {
			if doc, err = xcap.Delete(doc, selRule(r.ID)); err != nil {
				return nil, fmt.Errorf("simservs: starting rule %s: %w", r.ID, err)
			}
		}
	}
	for _, sel := range []*xcap.Selector{selRuleset, selCDIV} {
		b, _, err := xcap.Get(doc, sel)
		if errors.Is(err, xcap.ErrNoMatch) {
			continue
		}
		if err != nil {
			return nil, err
		}
		n, err := parse(b)
		if err != nil {
			return nil, err
		}
		if len(n.Nodes) != 0 || strings.TrimSpace(n.Text) != "" || hasAttrs(n) {
			break
		}
		if doc, err = xcap.Delete(doc, sel); err != nil {
			return nil, err
		}
	}
	return doc, nil
}

// hasAttrs reports whether an element has attributes other than namespace
// declarations.
func hasAttrs(n *node) bool {
	for _, a := range n.Attrs {
		if a.Name.Space != "xmlns" && !(a.Name.Space == "" && a.Name.Local == "xmlns") {
			return true
		}
	}
	return false
}
