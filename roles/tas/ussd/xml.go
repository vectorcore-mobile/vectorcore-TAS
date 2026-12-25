package ussd

import (
	"encoding/xml"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"vectorcore-tas/internal/multipart"
	"vectorcore-tas/internal/sip"
)

// contentType is the MIME type of a USSD message (TS 24.390 §5.1.3).
const contentType = "application/vnd.3gpp.ussd+xml"

// errUnspecified is an <error-code> of §5.1.3.3: "error - unspecified".
const errUnspecified = 1

// document is what the TAS reads of the XML document (§5.1.3.4). "Entity
// receiving the XML body ignores any unknown XML element" (§5.1.3.3).
type document struct {
	XMLName  xml.Name `xml:"ussd-data"`
	Language string   `xml:"language"`
	String   *string  `xml:"ussd-string"`
}

var errNoString = errors.New("no ussd-string")

// read returns the user's string. The examples of the spec (annex A) have white
// space around it.
func read(b []byte) (string, error) {
	var d document
	if err := xml.Unmarshal(b, &d); err != nil {
		return "", err
	}
	if d.String == nil {
		return "", errNoString
	}
	return strings.TrimSpace(*d.String), nil
}

// body returns the USSD document of an INVITE, which is one part of a
// multipart/mixed body (§4.5.4.1), or nil.
func body(m *sip.Message) []byte {
	ct := m.Get("Content-Type")
	if !multipart.IsMultipart(ct) {
		return nil
	}
	b, err := multipart.Parse(ct, m.Body)
	if err != nil {
		return nil
	}
	for _, p := range b.Parts {
		if p.ContentType() == contentType {
			return p.Content
		}
	}
	return nil
}

const header = `<?xml version="1.0" encoding="UTF-8"?>` + "\n"

var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// text is the document of an answer (§4.5.4.2: a <ussd-string> and a <language>).
func text(language, s string) []byte {
	return []byte(header + "<ussd-data><language>" + language + "</language><ussd-string>" + escape.Replace(s) + "</ussd-string></ussd-data>")
}

// refusal is the document of a request that is rejected (§4.5.4.2 item 3).
func refusal() []byte {
	return []byte(header + "<ussd-data><error-code>" + strconv.Itoa(errUnspecified) + "</error-code></ussd-data>")
}

// printable: s can stand in an XML 1.0 document (§2.2 of it).
func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return r < 0x20 && r != '\n' && r != '\t' || r == 0xfffe || r == 0xffff
	})
}
