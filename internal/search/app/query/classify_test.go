package query

import (
	"testing"
)

func TestClassify(t *testing.T) {
	t.Parallel()
	const (
		phone, number = ShapePhone, ShapeNumber
		gstin, text   = ShapeGSTIN, ShapeText
	)
	for q, want := range map[string]Shape{
		"9876543210":      phone | number,
		"9876":            phone | number,
		"+91 98765 43210": phone,
		"42":              number,
		"000123456789012": number,
		"27AAPFU0939F1ZV": gstin | text,
		"27aapfu0939f1zv": gstin | text,
		"INV-0012":        text | number,
		"Paracetamol 500": text | number,
		"Rahul Traders":   text,
	} {
		if got := classify(q); got != want {
			t.Errorf("Classify(%q) = %04b, want %04b", q, got, want)
		}
	}
}
