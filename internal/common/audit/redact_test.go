package audit

import "testing"

// The planted leak: a credential under any spelling, at any depth, never reaches the row.
func TestRedactPayload(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`{"password":"p"}`: `{"password":"[redacted]"}`,
		`{"a":[{"New_Password":"p","person_id":"x"}]}`: `{"a":[{"New_Password":"[redacted]","person_id":"x"}]}`,
		`{"refresh-token":"t","otp":123456}`:           `{"otp":"[redacted]","refresh-token":"[redacted]"}`,
		`{"apiKey":{"v":"k"},"n":9007199254740993}`:    `{"apiKey":"[redacted]","n":9007199254740993}`,
		`{"token_id":"x", "secretary":"y"}`:            `{"token_id":"x", "secretary":"y"}`,
		`not json`:                                     `not json`,
	} {
		if got := string(redactPayload([]byte(in))); got != want {
			t.Errorf("redactPayload(%s) = %s, want %s", in, got, want)
		}
	}
}
