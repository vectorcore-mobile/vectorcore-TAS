package simservs

import (
	"encoding/xml"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"vectorcore-tas/internal/xcap"
)

// AUID is the simservs XCAP application usage (TS 24.623 §6.2), and
// MIMEType the MIME type of its documents (TS 24.623 §6.2, Annex C).
const (
	AUID     = "simservs.ngn.etsi.org"
	MIMEType = "application/vnd.etsi.simservs+xml"
	// Document is the name of the user's document (TS 24.623 §6.2,
	// "Naming conventions").
	Document = "simservs.xml"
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

// startingServices are the service elements of the document the UE sees,
// with the active value each has when the user has not set it. TS 24.623
// §6.2 (authorization policies b, c): the owner may not create or remove a
// child element of <simservs>, nor an attribute of one, so every service
// the TAS keeps (docs/plans/m2.2-xcap.md decision 3) is in the document,
// each with its active attribute.
//
//   - communication-diversion: "true", the meaning of an absent active
//     attribute (TS 24.623 §6.1); the rules say what is forwarded.
//   - communication-waiting: "true", likewise (TS 24.615 §4.8.3: a
//     simservType). IR.92 §2.3.4: CW is terminal based; the phone acts on it.
//   - originating-identity-presentation-restriction: "false". The TAS does
//     not restrict the identity (decision 3: kept without effect), so the
//     document says what the network does. The iPhone shows active="true" as
//     "Show My Caller ID" off (vectorcore-xcap
//     docs/xcap_show_my_caller_id_clir_handoff.md, ref).
var startingServices = []struct{ name, active string }{
	{"originating-identity-presentation-restriction", "false"},
	{"communication-diversion", "true"},
	{"communication-waiting", "true"},
}

// withoutBarring is the simservs document without its barring elements.
func withoutBarring(doc []byte) ([]byte, error) {
	root, err := scan(doc)
	if err != nil {
		return nil, err
	}
	for i := len(root.children) - 1; i >= 0; i-- {
		if c := root.children[i]; c.space == NS && cbIndex(c.local) >= 0 {
			doc = replace(doc, c.start, c.end, nil)
		}
	}
	return doc, nil
}

func selService(name string) *xcap.Selector {
	return &xcap.Selector{Steps: []xcap.Step{{Name: nsName(NS, "simservs")}, {Name: nsName(NS, name)}}}
}

// UtView is the simservs document the UE sees over Ut: the user's stored
// document (nil: none) with every service element of startingServices (an
// active attribute added where it is absent, with the same meaning), and in
// communication-diversion the starting rules for every CDIV service that
// has no matching rule. Barring is left out: the operator sets it, not the
// phone (m2.4 decision 2), and Replace keeps the stored barring.
func UtView(stored []byte) ([]byte, error) {
	doc := stored
	if doc == nil {
		doc = []byte(emptyDocument)
	}
	doc, err := withoutBarring(doc)
	if err != nil {
		return nil, err
	}
	for _, sv := range startingServices {
		var err error
		if doc, err = withService(doc, sv.name, sv.active); err != nil {
			return nil, fmt.Errorf("simservs: starting %s: %w", sv.name, err)
		}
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

// withService makes sure the document has the service element with an active
// attribute: added last with the starting value when absent; an absent
// attribute written as "true", its meaning (TS 24.623 §6.1).
func withService(doc []byte, name, active string) ([]byte, error) {
	root, err := scan(doc)
	if err != nil {
		return nil, err
	}
	el := root.child(NS, name)
	if el == nil {
		return xcap.Put(doc, selService(name), []byte(`<`+name+` xmlns="`+NS+`" active="`+active+`"/>`))
	}
	n, err := parse(doc[el.start:el.end])
	if err != nil {
		return nil, err
	}
	if _, ok := n.attr("active"); ok {
		return doc, nil
	}
	at := el.open - 1 // before ">"
	if el.open == el.end {
		at = el.open - 2 // before "/>"
	}
	return replace(doc, at, at, []byte(` active="true"`)), nil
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
// them are removed, then a rule set left empty, then each service element
// that says no more than its starting form (no content, no attribute but
// active, with the starting value). What is left is stored; a document with
// no service element means no settings.
func FromUtView(view []byte) ([]byte, error) {
	cd, err := ParseCDIV(view)
	if err != nil {
		return nil, err
	}
	doc := view
	if cd != nil {
		for i := range cd.Rules {
			if r := &cd.Rules[i]; r.isStarting() {
				if doc, err = xcap.Delete(doc, selRule(r.ID)); err != nil {
					return nil, fmt.Errorf("simservs: starting rule %s: %w", r.ID, err)
				}
			}
		}
		b, _, err := xcap.Get(doc, selRuleset)
		if err == nil {
			n, err := parse(b)
			if err != nil {
				return nil, err
			}
			if len(n.Nodes) == 0 && strings.TrimSpace(n.Text) == "" && len(attrs(n)) == 0 {
				if doc, err = xcap.Delete(doc, selRuleset); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, sv := range startingServices {
		b, _, err := xcap.Get(doc, selService(sv.name))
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
		a := attrs(n)
		act, err := active(n)
		if err != nil {
			return nil, err
		}
		_, has := n.attr("active")
		if len(n.Nodes) != 0 || strings.TrimSpace(n.Text) != "" || len(a) > 1 || (len(a) == 1 && !has) ||
			strconv.FormatBool(act) != sv.active {
			if act {
				doc = withoutActiveTrue(doc, sv.name)
			}
			continue
		}
		if doc, err = xcap.Delete(doc, selService(sv.name)); err != nil {
			return nil, err
		}
	}
	return doc, nil
}

// activeTrue is an unprefixed active attribute with the value true (an
// xs:boolean, white space collapsed).
var activeTrue = regexp.MustCompile(`[ \t\r\n]+active[ \t\r\n]*=[ \t\r\n]*(?:"[ \t\r\n]*(?:true|1)[ \t\r\n]*"|'[ \t\r\n]*(?:true|1)[ \t\r\n]*')`)

// withoutActiveTrue takes active="true" off the service element: absent, it
// means the same (TS 24.623 §6.1), and UtView adds it again, so stored data
// stays as it was when read and written back.
func withoutActiveTrue(doc []byte, name string) []byte {
	root, err := scan(doc)
	if err != nil {
		return doc
	}
	el := root.child(NS, name)
	if el == nil {
		return doc
	}
	tag := doc[el.start:el.open]
	loc := activeTrue.FindIndex(tag)
	if loc == nil {
		return doc
	}
	return replace(doc, el.start+loc[0], el.start+loc[1], nil)
}

// attrs is an element's attributes other than namespace declarations.
func attrs(n *node) []xml.Attr {
	var out []xml.Attr
	for _, a := range n.Attrs {
		if a.Name.Space != "xmlns" && !(a.Name.Space == "" && a.Name.Local == "xmlns") {
			out = append(out, a)
		}
	}
	return out
}

// ErrOwnerPolicy: a change the owner of the document may not make (TS 24.623
// §6.2, authorization policies; answered with 409).
var ErrOwnerPolicy = errors.New("simservs: the owner may not create or remove a service element or its attributes (TS 24.623 §6.2)")

// CheckOwnerChange applies TS 24.623 §6.2's authorization policies b) and c)
// to a change from before to after: the same child elements of <simservs>,
// each with the same attributes (values may change, policy f). Policies d)
// and e) concern read-only elements and service capability fragments, which
// the TAS does not put in the document.
func CheckOwnerChange(before, after []byte) error {
	b, err := parse(before)
	if err != nil {
		return err
	}
	a, err := parse(after)
	if err != nil {
		return err
	}
	if len(a.Nodes) != len(b.Nodes) {
		return ErrOwnerPolicy
	}
	key := func(n *node) string {
		var names []string
		for _, x := range attrs(n) {
			names = append(names, x.Name.Space+" "+x.Name.Local)
		}
		sort.Strings(names)
		return n.XMLName.Space + " " + n.XMLName.Local + "|" + strings.Join(names, ",")
	}
	count := map[string]int{}
	for i := range b.Nodes {
		count[key(&b.Nodes[i])]++
	}
	for i := range a.Nodes {
		k := key(&a.Nodes[i])
		if count[k] == 0 {
			return fmt.Errorf("%w: %s", ErrOwnerPolicy, a.Nodes[i].XMLName.Local)
		}
		count[k]--
	}
	return nil
}
