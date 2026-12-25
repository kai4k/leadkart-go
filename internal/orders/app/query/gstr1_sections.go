package query

import "slices"

// Gstr1Section is a section of GSTR-1: one token set for the screen and the offline-tool files.
type Gstr1Section string

// The sections, in the order of the API's Gstr1Section enum.
const (
	SectionSummary Gstr1Section = "summary"
	SectionB2B     Gstr1Section = "b2b"
	SectionB2CL    Gstr1Section = "b2cl"
	SectionB2CS    Gstr1Section = "b2cs"
	SectionCDNR    Gstr1Section = "cdnr"
	SectionCDNUR   Gstr1Section = "cdnur"
	SectionNil     Gstr1Section = "nil"
	SectionHSNB2B  Gstr1Section = "hsn-b2b"
	SectionHSNB2C  Gstr1Section = "hsn-b2c"
	SectionDocs    Gstr1Section = "docs"
)

// gstr1Sections lists every section.
func gstr1Sections() []Gstr1Section {
	return []Gstr1Section{
		SectionSummary, SectionB2B, SectionB2CL, SectionB2CS, SectionCDNR,
		SectionCDNUR, SectionNil, SectionHSNB2B, SectionHSNB2C, SectionDocs,
	}
}

// ParseGstr1Section reads a section token.
func ParseGstr1Section(raw string) (Gstr1Section, bool) {
	s := Gstr1Section(raw)
	return s, slices.Contains(gstr1Sections(), s)
}
