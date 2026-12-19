package textlimit

import (
	"errors"
	"fmt"
	"strings"
)

// CorrectionReasonMaxLen bounds the reason a correction of a saved record is made with, in characters.
const CorrectionReasonMaxLen = 500

// CorrectionReason is the rule for the reason of a correction: trimmed, required, at most
// [CorrectionReasonMaxLen] characters.
func CorrectionReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", errors.New("reason required")
	}
	if err := Chars("reason", reason, CorrectionReasonMaxLen); err != nil {
		return "", fmt.Errorf("reason: %w", err)
	}
	return reason, nil
}
