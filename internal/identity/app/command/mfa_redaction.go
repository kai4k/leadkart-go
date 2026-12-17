package command

import "fmt"

// The values below hold an MFA secret, recovery codes, or a code that may be one (with the challenge
// token beside it). Each names itself in every printer and never what it holds (round 2 item 11):
// String, GoString, Format (every verb) and MarshalText (a JSON log line) all give its redacted line.

// String names the new factor's secret, never the secret or its URI.
func (MfaSecret) String() string {
	return "command.MfaSecret{secret:[REDACTED] otpauth_uri:[REDACTED]}"
}

// GoString is [MfaSecret.String].
func (s MfaSecret) GoString() string { return s.String() }

// Format prints [MfaSecret.String] for every verb.
func (s MfaSecret) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, s.String()) }

// MarshalText is [MfaSecret.String].
func (s MfaSecret) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// String names the confirmed enrolment's answer: how many codes and which continuation, never a code.
func (r MfaEnrolmentResult) String() string {
	return fmt.Sprintf("command.MfaEnrolmentResult{recovery_codes:%d[REDACTED] session:%t choice:%t}",
		len(r.RecoveryCodes), r.Session != nil, r.Choice != nil)
}

// GoString is [MfaEnrolmentResult.String].
func (r MfaEnrolmentResult) GoString() string { return r.String() }

// Format prints [MfaEnrolmentResult.String] for every verb.
func (r MfaEnrolmentResult) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, r.String()) }

// MarshalText is [MfaEnrolmentResult.String].
func (r MfaEnrolmentResult) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

// String counts the codes, never prints one.
func (c RecoveryCodes) String() string {
	return fmt.Sprintf("command.RecoveryCodes{%d[REDACTED]}", len(c))
}

// GoString is [RecoveryCodes.String].
func (c RecoveryCodes) GoString() string { return c.String() }

// Format prints [RecoveryCodes.String] for every verb.
func (c RecoveryCodes) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, c.String()) }

// MarshalText is [RecoveryCodes.String].
func (c RecoveryCodes) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// String names the command, never its challenge token or code.
func (MfaEnrolmentConfirmCommand) String() string {
	return "command.MfaEnrolmentConfirmCommand{token:[REDACTED] code:[REDACTED]}"
}

// GoString is [MfaEnrolmentConfirmCommand.String].
func (c MfaEnrolmentConfirmCommand) GoString() string { return c.String() }

// Format prints [MfaEnrolmentConfirmCommand.String] for every verb.
func (c MfaEnrolmentConfirmCommand) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, c.String()) }

// MarshalText is [MfaEnrolmentConfirmCommand.String].
func (c MfaEnrolmentConfirmCommand) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// String names the command, never its challenge token or code.
func (MfaLoginCommand) String() string {
	return "command.MfaLoginCommand{token:[REDACTED] code:[REDACTED]}"
}

// GoString is [MfaLoginCommand.String].
func (c MfaLoginCommand) GoString() string { return c.String() }

// Format prints [MfaLoginCommand.String] for every verb.
func (c MfaLoginCommand) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, c.String()) }

// MarshalText is [MfaLoginCommand.String].
func (c MfaLoginCommand) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// String names the command and its person, never its code.
func (c MeMfaEnrolmentConfirmCommand) String() string {
	return fmt.Sprintf("command.MeMfaEnrolmentConfirmCommand{person:%s code:[REDACTED]}", c.Session.PersonID)
}

// GoString is [MeMfaEnrolmentConfirmCommand.String].
func (c MeMfaEnrolmentConfirmCommand) GoString() string { return c.String() }

// Format prints [MeMfaEnrolmentConfirmCommand.String] for every verb.
func (c MeMfaEnrolmentConfirmCommand) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, c.String()) }

// MarshalText is [MeMfaEnrolmentConfirmCommand.String].
func (c MeMfaEnrolmentConfirmCommand) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// String names the command and its person, never its code or the token's claims.
func (c StepUpCommand) String() string {
	return fmt.Sprintf("command.StepUpCommand{person:%s code:[REDACTED]}", c.Session.PersonID)
}

// GoString is [StepUpCommand.String].
func (c StepUpCommand) GoString() string { return c.String() }

// Format prints [StepUpCommand.String] for every verb.
func (c StepUpCommand) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, c.String()) }

// MarshalText is [StepUpCommand.String].
func (c StepUpCommand) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// Round 3, M-B: the challenge token (a 5-minute credential a valid code turns into a session) and the company-choice
// token redact in every printer, as the values above do.

// String names the value, never its token (round 3, M-B).
func (MfaChallenge) String() string { return "command.MfaChallenge{token:[REDACTED]}" }

// GoString is [MfaChallenge.String].
func (v MfaChallenge) GoString() string { return v.String() }

// Format prints [MfaChallenge.String] for every verb.
func (v MfaChallenge) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, v.String()) }

// MarshalText is [MfaChallenge.String].
func (v MfaChallenge) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// String names the value, never its token (round 3, M-B).
func (MfaRequiredError) String() string { return "command.MfaRequiredError{token:[REDACTED]}" }

// GoString is [MfaRequiredError.String].
func (v MfaRequiredError) GoString() string { return v.String() }

// Format prints [MfaRequiredError.String] for every verb.
func (v MfaRequiredError) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, v.String()) }

// MarshalText is [MfaRequiredError.String].
func (v MfaRequiredError) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// String names the value, never its token (round 3, M-B).
func (CompanyChoice) String() string { return "command.CompanyChoice{token:[REDACTED]}" }

// GoString is [CompanyChoice.String].
func (v CompanyChoice) GoString() string { return v.String() }

// Format prints [CompanyChoice.String] for every verb.
func (v CompanyChoice) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, v.String()) }

// MarshalText is [CompanyChoice.String].
func (v CompanyChoice) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// String names the value, never its token (round 3, M-B).
func (CompanyChoiceRequiredError) String() string {
	return "command.CompanyChoiceRequiredError{token:[REDACTED]}"
}

// GoString is [CompanyChoiceRequiredError.String].
func (v CompanyChoiceRequiredError) GoString() string { return v.String() }

// Format prints [CompanyChoiceRequiredError.String] for every verb.
func (v CompanyChoiceRequiredError) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, v.String()) }

// MarshalText is [CompanyChoiceRequiredError.String].
func (v CompanyChoiceRequiredError) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// String names the value, never its token (round 3, M-B).
func (ChooseCompanyCommand) String() string { return "command.ChooseCompanyCommand{token:[REDACTED]}" }

// GoString is [ChooseCompanyCommand.String].
func (v ChooseCompanyCommand) GoString() string { return v.String() }

// Format prints [ChooseCompanyCommand.String] for every verb.
func (v ChooseCompanyCommand) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, v.String()) }

// MarshalText is [ChooseCompanyCommand.String].
func (v ChooseCompanyCommand) MarshalText() ([]byte, error) { return []byte(v.String()), nil }
