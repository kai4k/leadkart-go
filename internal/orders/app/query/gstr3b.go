package query

import (
	"cmp"
)

// Row31 is one row of GSTR-3B table 3.1, keyed "a" to "e".
type Row31 struct {
	Key string
	Gstr1Tax
}

// Row32 is the inter-state supply to unregistered persons at one place of supply (table 3.2).
type Row32 struct {
	PlaceOfSupply           string
	TaxablePaise, IGSTPaise int64
}

// Gstr3bOutward is the outward half of GSTR-3B, net of the period's notes.
type Gstr3bOutward struct {
	Rows31 []Row31
	Rows32 []Row32
}

// Outward3B derives GSTR-3B tables 3.1 and 3.2 from the same rows as GSTR-1.
// (b) zero-rated, (d) reverse charge and (e) non-GST stay zero: LeadKart sales record none.
func (g Gstr1) Outward3B() Gstr3bOutward {
	out := Gstr3bOutward{Rows31: []Row31{{Key: "a"}, {Key: "b"}, {Key: "c"}, {Key: "d"}, {Key: "e"}}}
	pos := map[string]*Row32{}
	taxed := func(tax Gstr1Tax, place string, interUnregistered bool, sign int64) {
		out.Rows31[0].add(tax, sign)
		if interUnregistered {
			r := at(pos, place, Row32{PlaceOfSupply: place})
			r.TaxablePaise += sign * tax.TaxablePaise
			r.IGSTPaise += sign * tax.IGSTPaise
		}
	}
	for _, r := range g.B2B {
		taxed(r.Gstr1Tax, r.PlaceOfSupply, false, 1)
	}
	for _, r := range g.B2CL {
		taxed(r.Gstr1Tax, r.PlaceOfSupply, true, 1)
	}
	for _, r := range g.B2CS {
		taxed(r.Gstr1Tax, r.PlaceOfSupply, r.InterState, 1)
	}
	for _, r := range g.CDNR {
		taxed(r.Gstr1Tax, r.PlaceOfSupply, false, -1)
	}
	for _, r := range g.CDNUR {
		taxed(r.Gstr1Tax, r.PlaceOfSupply, true, -1)
	}
	for _, r := range g.Nil {
		out.Rows31[2].TaxablePaise += r.NilPaise
	}
	out.Rows32 = sorted(pos, func(x, y Row32) int { return cmp.Compare(x.PlaceOfSupply, y.PlaceOfSupply) })
	return out
}
