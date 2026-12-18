package adapters

import (
	"crypto/hmac"
	"crypto/sha256"
)

// phoneKeyLabel domain-separates the lead phone key from every other stand-in under the same server secret.
const phoneKeyLabel = "platform-lead-phone/v1"

// PhoneKeyer gives a phone number (E.164) a keyed, non-reversible stand-in: the HMAC-SHA-256 of the number under a key
// derived as HMAC-SHA-256(server secret, label). The lead stores it so a company's own contact book can be matched to
// a lead ("already in your CRM") without either side storing the other's plain number in a shared index. The zero
// value keys nothing (the column stays NULL).
type PhoneKeyer struct {
	key []byte
}

// NewPhoneKeyer derives the key from the server secret; an empty secret yields the zero keyer.
func NewPhoneKeyer(serverSecret []byte) PhoneKeyer {
	if len(serverSecret) == 0 {
		return PhoneKeyer{}
	}
	mac := hmac.New(sha256.New, serverSecret)
	mac.Write([]byte(phoneKeyLabel))
	return PhoneKeyer{key: mac.Sum(nil)}
}

// Key is the stand-in of an E.164 number, or nil from the zero keyer or for an empty number.
func (k PhoneKeyer) Key(e164 string) []byte {
	if k.key == nil || e164 == "" {
		return nil
	}
	mac := hmac.New(sha256.New, k.key)
	mac.Write([]byte(e164))
	return mac.Sum(nil)
}
