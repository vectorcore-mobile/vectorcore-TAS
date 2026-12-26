package sh

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Repository is one RepositoryData element (ShDataType_Rel17.xsd
// tTransparentData; TS 29.328 §7.6.1).
type Repository struct {
	ServiceIndication string
	SequenceNumber    uint16 // tSequenceNumber: 0..65535
	// ServiceData is the content of the ServiceData element (tServiceData:
	// one element of any namespace), as received. nil when the element is
	// absent: in an Sh-Notif that is removed data (TS 29.328 §6.1.4.1), in an
	// Sh-Update it removes the data (§6.1.2.1 step 6).
	ServiceData []byte
}

// ShData is what an AS reads from an Sh-Data document about repository data.
type ShData struct {
	Repository []Repository
	// Deleted lists the IMS Public Identities in
	// Sh-Data/Extension/Extension/DeletedIdentities (tSh-Data-Extension2):
	// TS 29.328 §6.1.4.1 "Removal of Public Identity for which the AS has any
	// active subscription shall be indicated in the DeletedIdentities element".
	Deleted []string
	// Public lists the IMS Public Identities in Sh-Data/PublicIdentifiers
	// (§7.6.2; tPublicIdentity).
	Public []string
}

// NextSequence is the Sequence Number of the next change after n (TS 29.328
// §6.1.2.1): n+1, and 1 after 65535 (0 is only for new data).
func NextSequence(n uint16) uint16 {
	if n == 65535 {
		return 1
	}
	return n + 1
}

// XML shapes. Sh-Data has no target namespace (the XSD declares none).
type xShData struct {
	XMLName xml.Name `xml:"Sh-Data"`
	Public  struct {
		IMPU []string `xml:"IMSPublicIdentity"`
	} `xml:"PublicIdentifiers"`
	Repository []xRepository `xml:"RepositoryData"`
	Extension  *struct {
		Extension *struct {
			Deleted *struct {
				IMPU []string `xml:"IMSPublicIdentity"`
			} `xml:"DeletedIdentities"`
		} `xml:"Extension"`
	} `xml:"Extension"`
}

type xRepository struct {
	ServiceIndication string `xml:"ServiceIndication"`
	SequenceNumber    string `xml:"SequenceNumber"`
	ServiceData       *struct {
		Inner []byte `xml:",innerxml"`
	} `xml:"ServiceData"`
}

// ParseShData reads the repository data and deleted identities of an Sh-Data
// document. Other elements are ignored: they are other Data-References.
//
// The ServiceData content is returned as its bytes; a namespace prefix it
// uses but declares only on an outer element would be lost. The
// MMTelServices document declares its namespace on itself (TS 29.364 §7.2.1).
func ParseShData(b []byte) (ShData, error) {
	var x xShData
	d := xml.NewDecoder(bytes.NewReader(b))
	if err := d.Decode(&x); err != nil {
		return ShData{}, fmt.Errorf("sh: Sh-Data: %w", err)
	}
	var out ShData
	for _, r := range x.Repository {
		si := strings.TrimSpace(r.ServiceIndication)
		if si == "" {
			return ShData{}, errors.New("sh: RepositoryData without ServiceIndication")
		}
		n, err := strconv.ParseUint(strings.TrimSpace(r.SequenceNumber), 10, 16)
		if err != nil {
			return ShData{}, fmt.Errorf("sh: RepositoryData %q: SequenceNumber %q is not 0..65535", si, r.SequenceNumber)
		}
		rep := Repository{ServiceIndication: si, SequenceNumber: uint16(n)}
		if r.ServiceData != nil {
			rep.ServiceData = bytes.TrimSpace(r.ServiceData.Inner)
			if rep.ServiceData == nil {
				rep.ServiceData = []byte{}
			}
		}
		out.Repository = append(out.Repository, rep)
	}
	if e := x.Extension; e != nil && e.Extension != nil && e.Extension.Deleted != nil {
		for _, id := range e.Extension.Deleted.IMPU {
			if id = strings.TrimSpace(id); id != "" {
				out.Deleted = append(out.Deleted, id)
			}
		}
	}
	for _, id := range x.Public.IMPU {
		if id = strings.TrimSpace(id); id != "" {
			out.Public = append(out.Public, id)
		}
	}
	return out, nil
}

// Find returns the repository data of serviceIndication.
func (s ShData) Find(serviceIndication string) (Repository, bool) {
	for _, r := range s.Repository {
		if r.ServiceIndication == serviceIndication {
			return r, true
		}
	}
	return Repository{}, false
}

// EncodeUpdate is the Sh-Data of an Sh-Update with one RepositoryData
// (TS 29.328 §6.1.2.1). r.ServiceData must be one well-formed XML element, or
// nil to remove the data.
func EncodeUpdate(r Repository) ([]byte, error) {
	if r.ServiceIndication == "" {
		return nil, errors.New("sh: no Service-Indication")
	}
	var b bytes.Buffer
	b.WriteString(xml.Header)
	b.WriteString("<Sh-Data><RepositoryData><ServiceIndication>")
	if err := xml.EscapeText(&b, []byte(r.ServiceIndication)); err != nil {
		return nil, err
	}
	b.WriteString("</ServiceIndication><SequenceNumber>")
	b.WriteString(strconv.Itoa(int(r.SequenceNumber)))
	b.WriteString("</SequenceNumber>")
	if r.ServiceData != nil {
		if err := oneElement(r.ServiceData); err != nil {
			return nil, err
		}
		b.WriteString("<ServiceData>")
		b.Write(r.ServiceData)
		b.WriteString("</ServiceData>")
	}
	b.WriteString("</RepositoryData></Sh-Data>")
	return b.Bytes(), nil
}

// oneElement checks for one well-formed element and nothing else but
// whitespace or comments (tServiceData: one xs:any element).
func oneElement(b []byte) error {
	d := xml.NewDecoder(bytes.NewReader(b))
	depth, roots := 0, 0
	for {
		t, err := d.Token()
		if err != nil {
			if errors.Is(err, io.EOF) && depth == 0 && roots == 1 {
				return nil
			}
			if errors.Is(err, io.EOF) {
				return errors.New("sh: ServiceData must be one XML element")
			}
			return fmt.Errorf("sh: ServiceData: %w", err)
		}
		switch t := t.(type) {
		case xml.StartElement:
			if depth == 0 {
				roots++
			}
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) > 0 {
				return errors.New("sh: ServiceData has text outside its element")
			}
		case xml.ProcInst, xml.Directive:
			if depth == 0 {
				return errors.New("sh: ServiceData must be one XML element")
			}
		}
		if roots > 1 {
			return errors.New("sh: ServiceData must be one XML element")
		}
	}
}
