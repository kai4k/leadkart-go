package email_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/email"
)

// The derivation is pinned byte for byte: the phantom failed-login table stores these
// keys (ADR 0068 D12), so a change here would silently restart every phantom counter.
func TestPseudonymizer_IsTheHMACOfTheCanonicalAddressUnderTheLabelledKey(t *testing.T) {
	t.Parallel()
	secret := []byte("0123456789abcdef0123456789abcdef")
	const label = "leadkart/test/v1"
	derived := hmac.New(sha256.New, secret)
	derived.Write([]byte(label))
	mac := hmac.New(sha256.New, derived.Sum(nil))
	mac.Write([]byte("alice@example.com"))
	want := mac.Sum(nil)

	a, err := email.New("  Alice@Example.COM ")
	if err != nil {
		t.Fatal(err)
	}
	p := email.NewPseudonymizer(secret, label)
	if got := p.Of(a); !bytes.Equal(got, want) {
		t.Fatalf("Of = %x, want %x", got, want)
	}
}

// What a person typed has a stand-in whether or not it parses, so a caller that keys
// on it (a rate limit read before the handler) reveals nothing about which inputs are
// addresses. A parsing input shares its address's stand-in.
func TestPseudonymizer_OfInputCoversEveryInput(t *testing.T) {
	t.Parallel()
	p := email.NewPseudonymizer([]byte("server-secret-server-secret-1234"), "leadkart/test/v1")
	a, err := email.New("alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"alice@example.com", " ALICE@example.com", "<Alice@Example.com>"} {
		if !bytes.Equal(p.OfInput(raw), p.Of(a)) {
			t.Errorf("OfInput(%q) differs from the address's stand-in", raw)
		}
	}
	if bytes.Equal(p.OfInput("not-an-address"), p.OfInput("other-input")) {
		t.Error("two different non-addresses share a stand-in")
	}
	if !bytes.Equal(p.OfInput("Not-An-Address "), p.OfInput("not-an-address")) {
		t.Error("a non-address is not trimmed and lowercased")
	}
	if len(p.OfInput("")) != sha256.Size {
		t.Error("the empty input has no stand-in")
	}
}

// Two purposes under one secret never share stand-ins (domain separation).
func TestPseudonymizer_LabelsSeparatePurposes(t *testing.T) {
	t.Parallel()
	secret := []byte("server-secret-server-secret-1234")
	a, _ := email.New("alice@example.com")
	if bytes.Equal(email.NewPseudonymizer(secret, "one").Of(a), email.NewPseudonymizer(secret, "two").Of(a)) {
		t.Fatal("two labels gave the same stand-in")
	}
}

func TestNewPseudonymizer_RefusesAnEmptySecretOrLabel(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]func(){
		"secret": func() { email.NewPseudonymizer(nil, "label") },
		"label":  func() { email.NewPseudonymizer([]byte("secret"), "") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("want a panic")
				}
			}()
			f()
		})
	}
}
