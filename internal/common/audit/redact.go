package audit

import (
	"bytes"
	"encoding/json"
	"strings"
)

// redacted replaces the value of a secret member of an audit payload.
const redacted = "[redacted]"

// secretSuffixes are the endings of a payload member's name (case, "_" and "-" ignored) that mark its value
// as a credential. The audit feed is returned by the API, so no such value is ever stored: the writer, which
// every row built in Go goes through, redacts it.
var secretSuffixes = []string{"password", "passwordhash", "secret", "token", "otp", "apikey", "privatekey", "recoverycode", "recoverycodes"}

// redactPayload returns p with every secret member's value replaced, however deep it is nested. p is
// returned as it is when it holds none, or is not JSON (the jsonb column then refuses it).
func redactPayload(p []byte) []byte {
	if len(p) == 0 {
		return p
	}
	dec := json.NewDecoder(bytes.NewReader(p))
	dec.UseNumber() // re-marshalling must not round a large number
	var v any
	if dec.Decode(&v) != nil || !redactValue(v) {
		return p
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil // never store what holds a secret
	}
	return out
}

// redactValue redacts v in place and reports whether it changed anything.
func redactValue(v any) (changed bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, member := range x {
			if isSecretName(k) {
				x[k], changed = redacted, true
				continue
			}
			changed = redactValue(member) || changed
		}
	case []any:
		for _, member := range x {
			changed = redactValue(member) || changed
		}
	}
	return changed
}

func isSecretName(name string) bool {
	name = strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
	for _, s := range secretSuffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}
