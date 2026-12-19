// Package sharelink is an expiring public link to one archived document. Whoever holds its token may
// read that one file until the link expires or is revoked; only the token's SHA-256 is kept, and a
// link is never deleted (ADR 0091).
package sharelink

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid means a link cannot be built or revoked as asked.
var ErrInvalid = errors.New("share link: invalid")

// ErrNotFound means there is no such link.
var ErrNotFound = errors.New("share link: not found")

// ErrAlreadyRevoked means the link was revoked before.
var ErrAlreadyRevoked = errors.New("share link: already revoked")

// DefaultTTLDays is how long a link works when the caller says nothing; MaxTTLDays bounds what they say.
const (
	DefaultTTLDays = 7
	MaxTTLDays     = 30
)

const (
	tokenBytes     = 32
	maxReasonRunes = 500
)

// ID is a UUIDv7.
type ID string

// String returns the UUID text.
func (id ID) String() string { return string(id) }

// Author is who created or revoked a link.
type Author = rendition.Author

// ShareLink is the aggregate root.
type ShareLink struct {
	id           ID
	tenantID     tenant.ID
	renditionID  rendition.ID
	variant      rendition.Variant
	kind         kind.Slug
	sourceID     string
	tokenHash    [sha256.Size]byte
	expiresAt    time.Time
	createdAt    time.Time
	createdBy    Author
	revokedAt    time.Time
	revokeReason string
	revokedBy    Author
}

// NewToken answers a fresh token. Only its hash is ever stored.
func NewToken(random io.Reader) (string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := io.ReadFull(random, raw); err != nil {
		return "", fmt.Errorf("share link: token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// NewShareLink links token to r for ttlDays.
func NewShareLink(id ID, tenantID tenant.ID, r *rendition.Rendition, ttlDays int, token string, by Author, now time.Time) (*ShareLink, error) {
	hash, wellFormed := HashToken(token)
	switch {
	case id == "" || tenantID == "" || now.IsZero() || !wellFormed:
		return nil, fmt.Errorf("%w: id, tenant, time and a token required", ErrInvalid)
	case r == nil || r.TenantID() != tenantID:
		return nil, fmt.Errorf("%w: a rendition of the company required", ErrInvalid)
	case ttlDays < 1 || ttlDays > MaxTTLDays:
		return nil, fmt.Errorf("%w: ttl", ErrInvalid)
	case (by.MembershipID == "") == (by.OperatorPersonID == ""):
		return nil, fmt.Errorf("%w: exactly one author", ErrInvalid)
	}
	now = now.UTC()
	return &ShareLink{
		id: id, tenantID: tenantID, renditionID: r.ID(), variant: r.Key().Variant, kind: r.Key().Kind, sourceID: r.Key().SourceID,
		tokenHash: hash, expiresAt: now.AddDate(0, 0, ttlDays), createdAt: now, createdBy: by,
	}, nil
}

// HashToken answers the hash a token is stored under; false when it cannot be a token.
func HashToken(token string) ([sha256.Size]byte, bool) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != tokenBytes {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256(raw), true
}

// Stored is a link as the database holds it.
type Stored struct {
	ID           ID
	TenantID     tenant.ID
	RenditionID  rendition.ID
	Variant      rendition.Variant
	Kind         kind.Slug
	SourceID     string
	TokenHash    []byte
	ExpiresAt    time.Time
	CreatedAt    time.Time
	CreatedBy    Author
	RevokedAt    time.Time
	RevokeReason string
	RevokedBy    Author
}

// UnmarshalFromDB rebuilds a stored link; it does not validate.
func UnmarshalFromDB(s Stored) *ShareLink {
	l := &ShareLink{
		id: s.ID, tenantID: s.TenantID, renditionID: s.RenditionID, variant: s.Variant, kind: s.Kind, sourceID: s.SourceID,
		expiresAt: s.ExpiresAt.UTC(), createdAt: s.CreatedAt.UTC(), createdBy: s.CreatedBy,
		revokeReason: s.RevokeReason, revokedBy: s.RevokedBy,
	}
	if !s.RevokedAt.IsZero() {
		l.revokedAt = s.RevokedAt.UTC()
	}
	copy(l.tokenHash[:], s.TokenHash)
	return l
}

// Revoke ends the link for good, for a stated reason.
func (l *ShareLink) Revoke(reason string, by Author, now time.Time) error {
	if !l.revokedAt.IsZero() {
		return ErrAlreadyRevoked
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > maxReasonRunes || strings.ContainsRune(reason, 0) {
		return fmt.Errorf("%w: reason", ErrInvalid)
	}
	if (by.MembershipID == "") == (by.OperatorPersonID == "") || now.IsZero() {
		return fmt.Errorf("%w: exactly one author and a time", ErrInvalid)
	}
	l.revokedAt, l.revokeReason, l.revokedBy = now.UTC(), reason, by
	return nil
}

// Usable reports whether the link still opens its document at now.
func (l *ShareLink) Usable(now time.Time) bool {
	return l.revokedAt.IsZero() && now.Before(l.expiresAt)
}

// ID is the link's id.
func (l *ShareLink) ID() ID { return l.id }

// TenantID is the company that owns it.
func (l *ShareLink) TenantID() tenant.ID { return l.tenantID }

// RenditionID is the file it opens.
func (l *ShareLink) RenditionID() rendition.ID { return l.renditionID }

// Variant is which copy of the document it opens.
func (l *ShareLink) Variant() rendition.Variant { return l.variant }

// Of reports whether the link opens a file of that document.
func (l *ShareLink) Of(k kind.Slug, sourceID string) bool {
	return l.kind == k && l.sourceID == sourceID
}

// Kind is the kind of the document.
func (l *ShareLink) Kind() kind.Slug { return l.kind }

// SourceID is the business document it is of.
func (l *ShareLink) SourceID() string { return l.sourceID }

// TokenHash is the SHA-256 of its token.
func (l *ShareLink) TokenHash() [sha256.Size]byte { return l.tokenHash }

// ExpiresAt is when it stops working.
func (l *ShareLink) ExpiresAt() time.Time { return l.expiresAt }

// CreatedAt is when it was made.
func (l *ShareLink) CreatedAt() time.Time { return l.createdAt }

// CreatedBy is who made it.
func (l *ShareLink) CreatedBy() Author { return l.createdBy }

// RevokedAt is when it was revoked; zero while it was not.
func (l *ShareLink) RevokedAt() time.Time { return l.revokedAt }

// RevokeReason is why it was revoked.
func (l *ShareLink) RevokeReason() string { return l.revokeReason }

// RevokedBy is who revoked it.
func (l *ShareLink) RevokedBy() Author { return l.revokedBy }
