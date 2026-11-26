package crmlead

import "fmt"

// Source is where a lead came from: bought on the platform marketplace, or entered by hand
// (LB-2). It is derived, never stored: a lead minted from a purchase carries the purchase id.
type Source string

// Closed catalogue; wire-stable.
const (
	SourcePurchased Source = "purchased"
	SourceManual    Source = "manual"
)

// String returns the wire form.
func (s Source) String() string { return string(s) }

// IsValid reports whether s is a known source.
func (s Source) IsValid() bool { return s == SourcePurchased || s == SourceManual }

// ParseSource decodes an untrusted string into a [Source], or returns [ErrInvalid].
func ParseSource(raw string) (Source, error) {
	s := Source(raw)
	if !s.IsValid() {
		return "", fmt.Errorf("%w: source %q not in {purchased, manual}", ErrInvalid, raw)
	}
	return s, nil
}

// Source reports where the lead came from.
func (l *CrmLead) Source() Source {
	if l.sourcePurchaseID != "" {
		return SourcePurchased
	}
	return SourceManual
}
