package sharelink_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/documents/domain/sharelink"
)

var (
	now = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	by  = sharelink.Author{MembershipID: "m1"}
)

var target = sharelink.Target{Kind: "invoice", SourceID: "s1"}

func aLink(t *testing.T, ttl int) (*sharelink.ShareLink, string, error) {
	t.Helper()
	token, err := sharelink.NewToken(strings.NewReader(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	l, err := sharelink.NewShareLink("l1", "t1", target, ttl, token, by, now)
	return l, token, err
}

func TestShareLink_NewTTLBounds(t *testing.T) {
	t.Parallel()
	for _, ttl := range []int{-1, 0, 31} {
		if _, _, err := aLink(t, ttl); !errors.Is(err, sharelink.ErrInvalid) {
			t.Errorf("ttl %d: err = %v, want ErrInvalid", ttl, err)
		}
	}
	l, token, err := aLink(t, 7)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !l.ExpiresAt().Equal(now.Add(7 * 24 * time.Hour)) {
		t.Errorf("expires %s", l.ExpiresAt())
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || !bytes.Equal(raw, []byte(strings.Repeat("k", 32))) {
		t.Errorf("token %q does not decode to the 32 random bytes (%v)", token, err)
	}
	if l.TokenHash() != sha256.Sum256(raw) {
		t.Error("the link keeps the SHA-256 of the token's bytes")
	}
	if got, ok := sharelink.HashToken(token); !ok || got != l.TokenHash() {
		t.Error("HashToken does not answer the stored hash")
	}
	if l.Target() != target || l.Kind() != "invoice" || l.SourceID() != "s1" || l.TenantID() != tenancy.ID("t1") {
		t.Errorf("link %+v", l)
	}
}

func TestShareLink_NewNeedsADocument(t *testing.T) {
	t.Parallel()
	_, err := sharelink.NewShareLink("l1", "t1", sharelink.Target{Kind: "invoice"}, 7, strings.Repeat("A", 43), by, now)
	if !errors.Is(err, sharelink.ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
}

func TestShareLink_HashTokenRefusesWhatNoLinkWasIssuedAs(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"", "abc", strings.Repeat("!", 43), strings.Repeat("A", 44)} {
		if _, ok := sharelink.HashToken(token); ok {
			t.Errorf("token %q accepted", token)
		}
	}
}

func TestShareLink_UsableUntilExpiry(t *testing.T) {
	t.Parallel()
	l, _, err := aLink(t, 1)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !l.Usable(now.Add(24*time.Hour-time.Second)) || l.Usable(now.Add(24*time.Hour)) {
		t.Error("a link works before its expiry and not from it on")
	}
}

func TestShareLink_RevokeOnce(t *testing.T) {
	t.Parallel()
	l, _, err := aLink(t, 7)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, reason := range []string{"  ", strings.Repeat("x", 501)} {
		if err := l.Revoke(reason, by, now); !errors.Is(err, sharelink.ErrInvalid) {
			t.Errorf("reason of %d: err = %v, want ErrInvalid", len(reason), err)
		}
	}
	if err := l.Revoke(" sent to the wrong party ", by, now.Add(time.Hour)); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if l.Usable(now.Add(2*time.Hour)) || l.RevokeReason() != "sent to the wrong party" || l.RevokedBy() != by {
		t.Errorf("revoked link %+v", l)
	}
	if err := l.Revoke("again", by, now); !errors.Is(err, sharelink.ErrAlreadyRevoked) {
		t.Errorf("second revoke: %v", err)
	}
}
