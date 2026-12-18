package pagination

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
)

// A list cursor can stand on a row the caller may not see (a short page's resume key names the last
// row the walk scanned, in or out of the caller's scope). Google AIP-158 makes page tokens opaque for
// that reason: a cursor is sealed with AES-256-GCM, so it holds nothing a client can read, change or
// replay against another sort (ADR 0089 §3).
//
// Token = base64url( key-id byte || 12-byte nonce || ciphertext || tag ). The key-id byte is the first
// byte of SHA-256 of the key's id; it picks the key to try, so a ring of keys rotates: the front key
// seals, every key opens. The sort the cursor was issued for is the associated data, so a cursor of
// another sort fails to open.

const (
	sealKeyBytes   = 32
	sealNonceBytes = 12
	maxKeyIDLen    = 32
)

// CursorKey is one entry of the cursor keyring: an id (short, stored nowhere but in the key-id byte)
// and 32 random bytes.
type CursorKey struct {
	ID  string
	Key []byte
}

type sealKey struct {
	id   byte
	aead cipher.AEAD
}

// Sealer seals and opens cursor tokens under a keyring. It is immutable and safe for concurrent use.
type Sealer struct {
	keys []sealKey // the front key seals; every key opens
}

// NewSealer builds a Sealer over the ring, front key first. A ring must hold at least one key; every
// key is 32 bytes and has a unique non-empty id of at most 32 characters.
func NewSealer(ring []CursorKey) (*Sealer, error) {
	if len(ring) == 0 {
		return nil, errors.New("pagination: the cursor keyring is empty")
	}
	seen := map[string]bool{}
	out := make([]sealKey, 0, len(ring))
	for _, k := range ring {
		if k.ID == "" || len(k.ID) > maxKeyIDLen || seen[k.ID] {
			return nil, errors.New("pagination: cursor key ids are unique, 1 to 32 characters")
		}
		if len(k.Key) != sealKeyBytes {
			return nil, fmt.Errorf("pagination: cursor key %q is %d bytes, want %d", k.ID, len(k.Key), sealKeyBytes)
		}
		seen[k.ID] = true
		block, err := aes.NewCipher(k.Key)
		if err != nil {
			return nil, fmt.Errorf("pagination: cursor key %q: %w", k.ID, err)
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, fmt.Errorf("pagination: cursor key %q: %w", k.ID, err)
		}
		out = append(out, sealKey{id: sha256.Sum256([]byte(k.ID))[0], aead: aead})
	}
	return &Sealer{keys: out}, nil
}

// Seal encrypts plain under the front key, binding it to ad (the sort the cursor is issued for).
func (s *Sealer) Seal(plain []byte, ad string) (string, error) {
	front := s.keys[0]
	buf := make([]byte, 1+sealNonceBytes, 1+sealNonceBytes+len(plain)+front.aead.Overhead())
	buf[0] = front.id
	if _, err := rand.Read(buf[1:]); err != nil {
		return "", fmt.Errorf("pagination: cursor nonce: %w", err)
	}
	sealed := front.aead.Seal(buf, buf[1:1+sealNonceBytes], plain, []byte(ad))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Open decrypts a token made under any key of the ring for ad. Anything else, a changed byte, another
// sort, a key no longer configured, a plain base64 cursor, is [ErrInvalidCursor].
func (s *Sealer) Open(token, ad string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, fmt.Errorf("%w: base64: %w", ErrInvalidCursor, err)
	}
	if len(raw) < 1+sealNonceBytes {
		return nil, fmt.Errorf("%w: too short", ErrInvalidCursor)
	}
	nonce, body := raw[1:1+sealNonceBytes], raw[1+sealNonceBytes:]
	for _, k := range s.keys {
		if k.id != raw[0] {
			continue
		}
		if plain, err := k.aead.Open(nil, nonce, body, []byte(ad)); err == nil {
			return plain, nil
		}
	}
	return nil, fmt.Errorf("%w: not sealed by this API for this sort", ErrInvalidCursor)
}

var (
	active   atomic.Pointer[Sealer]
	fallback struct {
		once sync.Once
		s    *Sealer
	}
)

// UseCursorKeys sets the keyring [Encode] and [DecodeFor] use. cmd/api calls it once at start with Pagination.CursorKeys (the worker mints
// and opens no cursor); config.Validate requires the keys in staging and production.
func UseCursorKeys(ring []CursorKey) error {
	s, err := NewSealer(ring)
	if err != nil {
		return err
	}
	active.Store(s)
	return nil
}

// sealer is the active ring. With none set (development and test only: config.Validate refuses it
// elsewhere) it is one random key of this process, so cursors die at a restart.
func sealer() *Sealer {
	if s := active.Load(); s != nil {
		return s
	}
	fallback.once.Do(func() {
		k := make([]byte, sealKeyBytes)
		if _, err := rand.Read(k); err != nil {
			panic("pagination: no randomness for the cursor key: " + err.Error())
		}
		s, err := NewSealer([]CursorKey{{ID: "process", Key: k}})
		if err != nil {
			panic(err)
		}
		fallback.s = s
	})
	return fallback.s
}
