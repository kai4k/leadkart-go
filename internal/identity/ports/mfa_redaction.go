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

// Round 3, M-B: the bodies carrying a challenge or company-choice token.

// String names the body, never its token.
func (MfaChallengeProblem) String() string { return "ports.MfaChallengeProblem{token:[REDACTED]}" }

// GoString is [MfaChallengeProblem.String].
func (r MfaChallengeProblem) GoString() string { return r.String() }

// Format prints [MfaChallengeProblem.String] for every verb.
func (r MfaChallengeProblem) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// String names the body, never its token.
func (MfaTokenRequest) String() string { return "ports.MfaTokenRequest{token:[REDACTED]}" }

// GoString is [MfaTokenRequest.String].
func (r MfaTokenRequest) GoString() string { return r.String() }

// Format prints [MfaTokenRequest.String] for every verb.
func (r MfaTokenRequest) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// String names the body, never its token.
func (CompanyChoiceDto) String() string { return "ports.CompanyChoiceDto{token:[REDACTED]}" }

// GoString is [CompanyChoiceDto.String].
func (r CompanyChoiceDto) GoString() string { return r.String() }

// Format prints [CompanyChoiceDto.String] for every verb.
func (r CompanyChoiceDto) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// String names the body, never its token.
func (CompanyChoiceRequiredProblem) String() string {
	return "ports.CompanyChoiceRequiredProblem{token:[REDACTED]}"
}

// GoString is [CompanyChoiceRequiredProblem.String].
func (r CompanyChoiceRequiredProblem) GoString() string { return r.String() }

// Format prints [CompanyChoiceRequiredProblem.String] for every verb.
func (r CompanyChoiceRequiredProblem) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// String names the body, never its token.
func (CompanyChoiceListRequest) String() string {
	return "ports.CompanyChoiceListRequest{token:[REDACTED]}"
}

// GoString is [CompanyChoiceListRequest.String].
func (r CompanyChoiceListRequest) GoString() string { return r.String() }

// Format prints [CompanyChoiceListRequest.String] for every verb.
func (r CompanyChoiceListRequest) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }

// String names the body, never its token.
func (CompanyChoiceRequest) String() string { return "ports.CompanyChoiceRequest{token:[REDACTED]}" }

// GoString is [CompanyChoiceRequest.String].
func (r CompanyChoiceRequest) GoString() string { return r.String() }

// Format prints [CompanyChoiceRequest.String] for every verb.
func (r CompanyChoiceRequest) Format(s fmt.State, _ rune) { _, _ = fmt.Fprint(s, r.String()) }
