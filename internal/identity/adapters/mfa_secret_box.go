package adapters

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// mfaKeySize is an AES-256 key.
const mfaKeySize = 32

// mfaRecoveryInfo separates the recovery-code HMAC key from the sealing key of the same keyring entry.
const mfaRecoveryInfo = "mfa-recovery"

// MfaKey is one entry of the MFA keyring (LEADKART_IDENTITY__MFA_KEYS): an id stored with what it made,
// and 32 random bytes.
type MfaKey struct {
	ID     string
	Secret []byte
}

// MfaSecretBox implements [mfa.SecretBox]: AES-256-GCM with a 12-byte random nonce in front of the
// ciphertext, and HMAC-SHA256 under a key derived per keyring entry with HKDF (info "mfa-recovery"), so
// the sealing key never MACs. The first entry seals and MACs; every entry opens and is tried by MACAll.
// Neither the keys nor what they guard are ever logged.
type MfaSecretBox struct {
	order []string
	aeads map[string]cipher.AEAD
	macs  map[string][]byte
}

var _ mfa.SecretBox = (*MfaSecretBox)(nil)

// NewMfaSecretBox builds the box over keys, the first in front; each key needs a unique id and 32 bytes.
func NewMfaSecretBox(keys []MfaKey) (*MfaSecretBox, error) {
	if len(keys) == 0 {
		return nil, errors.New("adapters: the MFA keyring is empty")
	}
	b := &MfaSecretBox{aeads: make(map[string]cipher.AEAD, len(keys)), macs: make(map[string][]byte, len(keys))}
	for _, k := range keys {
		if k.ID == "" || len(k.Secret) != mfaKeySize {
			return nil, fmt.Errorf("adapters: MFA key %q needs an id and %d bytes", k.ID, mfaKeySize)
		}
		if _, dup := b.aeads[k.ID]; dup {
			return nil, fmt.Errorf("adapters: MFA key id %q repeated", k.ID)
		}
		block, err := aes.NewCipher(k.Secret)
		if err != nil {
			return nil, fmt.Errorf("adapters: MFA key %q: %w", k.ID, err)
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, fmt.Errorf("adapters: MFA key %q: %w", k.ID, err)
		}
		mac, err := hkdf.Key(sha256.New, k.Secret, nil, mfaRecoveryInfo, sha256.Size)
		if err != nil {
			return nil, fmt.Errorf("adapters: MFA key %q: %w", k.ID, err)
		}
		b.order = append(b.order, k.ID)
		b.aeads[k.ID], b.macs[k.ID] = aead, mac
	}
	return b, nil
}

// Seal satisfies [mfa.SecretBox]. The additional data is the key id and aad (the factor's context:
// its id and its person), so a ciphertext moved to another key id, factor or person does not open
// (review sec1 M3).
func (b *MfaSecretBox) Seal(plain, aad []byte) (string, []byte, error) {
	id := b.order[0]
	aead := b.aeads[id]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", nil, fmt.Errorf("adapters: MFA nonce: %w", err)
	}
	return id, aead.Seal(nonce, nonce, plain, boxAD(id, aad)), nil
}

// Open satisfies [mfa.SecretBox].
func (b *MfaSecretBox) Open(keyID string, ct, aad []byte) ([]byte, error) {
	aead, ok := b.aeads[keyID]
	if !ok {
		return nil, fmt.Errorf("adapters: MFA key %q is not configured", keyID)
	}
	if len(ct) < aead.NonceSize() {
		return nil, errors.New("adapters: MFA ciphertext too short")
	}
	plain, err := aead.Open(nil, ct[:aead.NonceSize()], ct[aead.NonceSize():], boxAD(keyID, aad))
	if err != nil {
		return nil, errors.New("adapters: MFA ciphertext does not open") // never the plain or the key
	}
	return plain, nil
}

// FrontKeyID satisfies [mfa.SecretBox].
func (b *MfaSecretBox) FrontKeyID() string { return b.order[0] }

// boxAD is the AEAD additional data: the key id, a separator no key id holds, then the caller's aad.
func boxAD(keyID string, aad []byte) []byte {
	return append([]byte(keyID+"\x00"), aad...)
}

// MAC satisfies [mfa.SecretBox].
func (b *MfaSecretBox) MAC(plain []byte) (string, []byte) {
	id := b.order[0]
	return id, b.sum(id, plain)
}

// MACAll satisfies [mfa.SecretBox].
func (b *MfaSecretBox) MACAll(plain []byte) map[string][]byte {
	out := make(map[string][]byte, len(b.order))
	for _, id := range b.order {
		out[id] = b.sum(id, plain)
	}
	return out
}

func (b *MfaSecretBox) sum(id string, plain []byte) []byte {
	m := hmac.New(sha256.New, b.macs[id])
	m.Write(plain)
	return m.Sum(nil)
}

// String names the keyring entry, never its key (round 2 item 11).
func (k MfaKey) String() string { return fmt.Sprintf("adapters.MfaKey{id:%s secret:[REDACTED]}", k.ID) }

// GoString is [MfaKey.String].
func (k MfaKey) GoString() string { return k.String() }

// Format prints [MfaKey.String] for every verb.
func (k MfaKey) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, k.String()) }

// MarshalText is [MfaKey.String]: a JSON log line never carries the key.
func (k MfaKey) MarshalText() ([]byte, error) { return []byte(k.String()), nil }

// String names the box's keys, the front first, never a key or a derived MAC key.
func (b *MfaSecretBox) String() string {
	return fmt.Sprintf("adapters.MfaSecretBox{keys:%s secrets:[REDACTED]}", strings.Join(b.order, ","))
}

// GoString is [MfaSecretBox.String].
func (b *MfaSecretBox) GoString() string { return b.String() }

// Format prints [MfaSecretBox.String] for every verb.
func (b *MfaSecretBox) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, b.String()) }

// MarshalText is [MfaSecretBox.String].
func (b *MfaSecretBox) MarshalText() ([]byte, error) { return []byte(b.String()), nil }
