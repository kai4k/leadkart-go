package crmlead

import "fmt"

// Source is where a lead came from: bought on the platform marketplace, entered by hand (LB-2), or
// brought in by a workbook import (a customer). It is derived, never stored: a lead minted from a
// purchase carries the purchase id, an imported one its import id.
type Source string

// Closed catalogue; wire-stable.
const (
	SourcePurchased Source = "purchased"
	SourceManual    Source = "manual"
	SourceImported  Source = "imported"
)

// String returns the wire form.
func (s Source) String() string { return string(s) }

// IsValid reports whether s is a known source.
func (s Source) IsValid() bool {
	return s == SourcePurchased || s == SourceManual || s == SourceImported
}

// ParseSource decodes an untrusted string into a [Source], or returns [ErrInvalid].
func ParseSource(raw string) (Source, error) {
	s := Source(raw)
	if !s.IsValid() {
		return "", fmt.Errorf("%w: source %q not in {purchased, manual, imported}", ErrInvalid, raw)
	}
	return s, nil
}

// Source reports where the lead came from.
func (l *CrmLead) Source() Source {
	switch {
	case l.sourcePurchaseID != "":
		return SourcePurchased
	case l.importID != "":
		return SourceImported
	default:
		return SourceManual
	}
}
