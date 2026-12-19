package product

import (
	"errors"
	"fmt"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// CorrectionReasonMaxLen bounds the reason a correction is made with, in characters.
const CorrectionReasonMaxLen = 500

// TrimCorrectionReason is the rule for the reason of a correction, to a product or one of its batches:
// required, at most [CorrectionReasonMaxLen] characters.
func TrimCorrectionReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", errors.New("reason required")
	}
	if err := textlimit.Chars("reason", reason, CorrectionReasonMaxLen); err != nil {
		return "", fmt.Errorf("reason: %w", err)
	}
	return reason, nil
}
