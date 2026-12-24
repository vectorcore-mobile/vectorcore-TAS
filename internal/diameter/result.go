package diameter

import (
	"fmt"

	"vectorcore-tas/internal/diameter/codec"
)

// Result is the result of an answer.
type Result struct {
	Code         uint32
	Experimental bool // from Experimental-Result (Vendor-Id 10415)
}

// Success reports DIAMETER_SUCCESS.
func (r Result) Success() bool { return !r.Experimental && r.Code == codec.DiameterSuccess }

// Is reports the experimental result code c.
func (r Result) Is(c uint32) bool { return r.Experimental && r.Code == c }

func (r Result) String() string {
	if r.Experimental {
		return fmt.Sprintf("experimental %d", r.Code)
	}
	return fmt.Sprintf("%d", r.Code)
}

// ResultOf reads Result-Code, else Experimental-Result (RFC 6733 §7.6). The
// zero Result means the answer has neither.
func ResultOf(m *codec.Message) Result {
	if a := m.FindAVP(codec.CodeResultCode, 0); a != nil {
		v, _ := a.Uint32()
		return Result{Code: v}
	}
	if a := m.FindAVP(codec.CodeExperimentalResult, 0); a != nil {
		list, _ := codec.DecodeGrouped(a)
		var r Result
		for _, x := range list {
			switch x.Code {
			case codec.CodeVendorID:
				v, _ := x.Uint32()
				r.Experimental = v == codec.Vendor3GPP
			case codec.CodeExperimentalResultCode:
				r.Code, _ = x.Uint32()
			}
		}
		return r
	}
	return Result{}
}

// Group makes a grouped AVP of children that always encode.
func Group(code, vendor uint32, flags byte, children ...*codec.AVP) *codec.AVP {
	a, err := codec.NewGrouped(code, vendor, flags, children)
	if err != nil {
		panic("diameter: " + err.Error()) // only for a child too long for its length field
	}
	return a
}

// VendorSpecific is the Vendor-Specific-Application-Id of a 3GPP
// authentication application (RFC 6733 §6.11).
func VendorSpecific(app uint32) *codec.AVP {
	return Group(codec.CodeVendorSpecificApplicationID, 0, codec.FlagMandatory,
		codec.NewUint32(codec.CodeVendorID, 0, codec.FlagMandatory, codec.Vendor3GPP),
		codec.NewUint32(codec.CodeAuthApplicationID, 0, codec.FlagMandatory, app))
}
