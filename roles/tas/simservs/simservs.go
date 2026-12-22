// Package simservs reads a user's supplementary service settings: the simservs
// XML document of TS 24.623 V17.2.0 (§6.2, XCAP application usage
// "simservs.ngn.etsi.org"), and in it the communication diversion part of
// TS 24.604 V17.0.0 §4.9.
//
// Only reading and rule selection are here; storing the documents and serving
// them over Ut are elsewhere.
package simservs

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Namespaces (TS 24.623 §6.2; RFC 4745 §13; OMA XDM common policy).
const (
	NS    = "http://uri.etsi.org/ngn/params/xml/simservs/xcap"
	NSCP  = "urn:ietf:params:xml:ns:common-policy"
	NSOCP = "urn:oma:xml:xdm:common-policy"
)

// NoReplyTimer bounds: TS 24.604 §4.9.2 (XML schema, element NoReplyTimer:
// minInclusive 5, maxInclusive 180), in seconds.
const (
	MinNoReplyTimer = 5
	MaxNoReplyTimer = 180
)

// node is any XML element.
type node struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []node     `xml:",any"`
	Text    string     `xml:",chardata"`
}

func (n *node) is(space, local string) bool {
	return n.XMLName.Space == space && n.XMLName.Local == local
}

func (n *node) attr(local string) (string, bool) {
	for _, a := range n.Attrs {
		if a.Name.Local == local && (a.Name.Space == "" || a.Name.Space == n.XMLName.Space) {
			return a.Value, true
		}
	}
	return "", false
}

func (n *node) child(space, local string) *node {
	for i := range n.Nodes {
		if n.Nodes[i].is(space, local) {
			return &n.Nodes[i]
		}
	}
	return nil
}

func parse(b []byte) (*node, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	var root node
	if err := d.Decode(&root); err != nil {
		return nil, fmt.Errorf("simservs: %w", err)
	}
	// Nothing but white space, comments and processing instructions may follow.
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, errors.New("simservs: text after the root element")
			}
		case xml.StartElement:
			return nil, errors.New("simservs: more than one root element")
		}
	}
	return &root, nil
}

// xsBoolean reads an xs:boolean ("true", "false", "1", "0"; XML Schema Part 2
// §3.2.2), surrounding white space allowed (whiteSpace collapse).
func xsBoolean(s string) (bool, error) {
	switch strings.TrimSpace(s) {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	}
	return false, fmt.Errorf("simservs: %q is not a boolean", strings.TrimSpace(s))
}

// active reads the "active" attribute of a service element: TS 24.623 §6.2
// "When the "active" attribute is absent on a service element, it indicates
// that the service is activated."
func active(n *node) (bool, error) {
	v, ok := n.attr("active")
	if !ok {
		return true, nil
	}
	return xsBoolean(v)
}

// Check reports whether b is a simservs document that this package can read:
// well-formed, with a <simservs> root (TS 24.623 §6.2) whose services it
// knows are valid. Unknown services are allowed (TS 24.623 §6.2: "Elements
// and attributes from different namespaces can be present as well").
func Check(b []byte) error {
	root, err := parse(b)
	if err != nil {
		return err
	}
	if !root.is(NS, "simservs") {
		return errors.New("simservs: the root element is not simservs in namespace " + NS)
	}
	if _, err = cdivOf(root); err != nil {
		return err
	}
	if _, err = cbOf(root); err != nil {
		return err
	}
	for i := range root.Nodes {
		if err := checkSimple(&root.Nodes[i]); err != nil {
			return err
		}
	}
	return nil
}

// checkSimple checks communication-waiting (TS 24.615 §4.8.3: a simservType,
// only the active attribute) and originating-identity-presentation-restriction
// (TS 24.607 §4.10.2: active, and an optional default-behaviour). Other
// elements are not checked here.
func checkSimple(n *node) error {
	switch {
	case n.is(NS, "communication-waiting"):
		if len(n.Nodes) != 0 || strings.TrimSpace(n.Text) != "" {
			return errors.New("simservs: communication-waiting has no content")
		}
	case n.is(NS, "originating-identity-presentation-restriction"):
		if strings.TrimSpace(n.Text) != "" {
			return errors.New("simservs: text in originating-identity-presentation-restriction")
		}
		for i, c := range n.Nodes {
			if !c.is(NS, "default-behaviour") || i > 0 {
				return errors.New("simservs: originating-identity-presentation-restriction holds only one default-behaviour")
			}
			if v := strings.TrimSpace(c.Text); v != "presentation-restricted" && v != "presentation-not-restricted" {
				return fmt.Errorf("simservs: default-behaviour %q", v)
			}
		}
	default:
		return nil
	}
	_, err := active(n)
	return err
}

// timeNow is the clock, for tests.
var timeNow = time.Now

// parseTime reads an xs:dateTime that carries a time zone.
//
// OPEN: RFC 4745 §7.4 says only "Times are expressed in XML dateTime format";
// a dateTime without a time zone (allowed by XML Schema) gives no instant
// without knowing whose local time is meant. Such a time is refused here, so
// the validity condition is false.
func parseTime(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
}

// atoi reads a non-negative decimal integer, white space allowed.
func atoi(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("simservs: %q is not a non-negative integer", strings.TrimSpace(s))
	}
	return n, nil
}
