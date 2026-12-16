package mfa

// SecretBox is the MFA keyring as the domain sees it (a port: the adapter implements it). The first
// configured key seals and MACs; every configured key opens and is tried by MACAll, so a rotation that
// puts a new key in front keeps what the old keys made readable while they stay configured.
type SecretBox interface {
	// Seal encrypts plain under the first key and names it.
	Seal(plain []byte) (keyID string, ct []byte, err error)
	// Open decrypts ct under the key keyID names; an unknown key or a forged ct is an error.
	Open(keyID string, ct []byte) ([]byte, error)
	// MAC is the HMAC of plain under the first key, and that key's id.
	MAC(plain []byte) (keyID string, sum []byte)
	// MACAll is the HMAC of plain under every configured key, by key id.
	MACAll(plain []byte) map[string][]byte
}
