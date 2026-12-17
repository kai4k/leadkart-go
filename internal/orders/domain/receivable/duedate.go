package receivable

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrInvalid is the sentinel for a refused due-date change or reminder. Map to HTTP 422.
var ErrInvalid = errors.New("receivable: invalid")

// ErrNotFound is the answer for an invoice with no receivable row. Map to HTTP 404.
var ErrNotFound = errors.New("receivable: not found")

// ErrOpening is money judged on an invoice that is issued but whose receivable has not opened yet:
// orders.invoice_issued.v1's money step opens it a moment after the issue (plan 2 Task 3, F4). The write is refused,
// to be tried again in a few seconds. Map to HTTP 409 receivable_opening.
var ErrOpening = errors.New("receivable: the invoice's balance is still opening; try again in a few seconds")

// MaxReasonChars bounds the reason of a due-date change and the note of a reminder (the columns' CHECKs).
const MaxReasonChars = 500

// CheckDueDateChange validates an extension of an invoice's due date: a reason is required and
// the new date may not be earlier than the invoice's own date (issuedOn, the business day it was
// issued). Moving the date earlier than the current one is allowed (a customer agreed shorter
// terms), but never before the invoice existed.
func CheckDueDateChange(issuedOn, from, to time.Time, reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", fmt.Errorf("%w: a reason is required", ErrInvalid)
	}
	if n := len([]rune(reason)); n > MaxReasonChars {
		return "", fmt.Errorf("%w: reason is %d characters, at most %d", ErrInvalid, n, MaxReasonChars)
	}
	if to.Before(issuedOn) {
		return "", fmt.Errorf("%w: due date may not be before the invoice date", ErrInvalid)
	}
	if to.Equal(from) {
		return "", fmt.Errorf("%w: due date is unchanged", ErrInvalid)
	}
	return reason, nil
}

// Channel is how a customer was reminded.
type Channel string

// The closed set.
const (
	ChannelWhatsApp Channel = "whatsapp"
	ChannelCall     Channel = "call"
	ChannelEmail    Channel = "email"
	ChannelVisit    Channel = "visit"
	ChannelOther    Channel = "other"
)

// IsValid reports whether c is a known channel.
func (c Channel) IsValid() bool {
	switch c {
	case ChannelWhatsApp, ChannelCall, ChannelEmail, ChannelVisit, ChannelOther:
		return true
	}
	return false
}

// CheckReminder validates a reminder log entry and returns the trimmed note.
func CheckReminder(c Channel, note string) (string, error) {
	if !c.IsValid() {
		return "", fmt.Errorf("%w: channel %q is not known", ErrInvalid, c)
	}
	note = strings.TrimSpace(note)
	if n := len([]rune(note)); n > MaxReasonChars {
		return "", fmt.Errorf("%w: note is %d characters, at most %d", ErrInvalid, n, MaxReasonChars)
	}
	return note, nil
}
