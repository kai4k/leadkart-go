package ports

import "fmt"

// The MFA bodies below carry a secret, recovery codes or a code. Their JSON is the answer (or the
// request) itself, so they keep their encoding (no MarshalText: encoding/json would send the redacted
// line), but every fmt printer gives a line that names the body and never what it carries (round 2
// item 11).

// String names the body, never the secret or its URI.
func (MfaSecretResponse) String() string {
	return "ports.MfaSecretResponse{secret:[REDACTED] otpauth_uri:[REDACTED]}"
}

// GoString is [MfaSecretResponse.String].
func (r MfaSecretResponse) GoString() string { return r.String() }

// Format prints [MfaSecretResponse.String] for every verb.
func (r MfaSecretResponse) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// String names the body, never its challenge token or code.
func (MfaCodeRequest) String() string {
	return "ports.MfaCodeRequest{mfa_token:[REDACTED] code:[REDACTED]}"
}

// GoString is [MfaCodeRequest.String].
func (r MfaCodeRequest) GoString() string { return r.String() }

// Format prints [MfaCodeRequest.String] for every verb.
func (r MfaCodeRequest) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// String names the body, never its code.
func (MfaCodeOnlyRequest) String() string { return "ports.MfaCodeOnlyRequest{code:[REDACTED]}" }

// GoString is [MfaCodeOnlyRequest.String].
func (r MfaCodeOnlyRequest) GoString() string { return r.String() }

// Format prints [MfaCodeOnlyRequest.String] for every verb.
func (r MfaCodeOnlyRequest) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// String counts the codes and names the continuation, never a code or a token.
func (r MfaEnrolmentConfirmationResponse) String() string {
	return fmt.Sprintf("ports.MfaEnrolmentConfirmationResponse{recovery_codes:%d[REDACTED] session:%t company_choice:%t}",
		len(r.RecoveryCodes), r.Session != nil, r.CompanyChoice != nil)
}

// GoString is [MfaEnrolmentConfirmationResponse.String].
func (r MfaEnrolmentConfirmationResponse) GoString() string { return r.String() }

// Format prints [MfaEnrolmentConfirmationResponse.String] for every verb.
func (r MfaEnrolmentConfirmationResponse) Format(s fmt.State, _ rune) {
	_, _ = fmt.Fprint(s, r.String())
}

// String counts the codes, never prints one.
func (r RecoveryCodesResponse) String() string {
	return fmt.Sprintf("ports.RecoveryCodesResponse{recovery_codes:%d[REDACTED]}", len(r.RecoveryCodes))
}

// GoString is [RecoveryCodesResponse.String].
func (r RecoveryCodesResponse) GoString() string { return r.String() }

// Format prints [RecoveryCodesResponse.String] for every verb.
func (r RecoveryCodesResponse) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }
