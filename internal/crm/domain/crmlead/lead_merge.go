package crmlead

import (
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
)

// campaignMax is the campaign label's limit in characters, the unit of the column CHECK.
const campaignMax = 80

// validChannel reports whether c is how a lead reached the company: the closed set of the column CHECK, "" = not recorded.
func validChannel(c string) bool {
	switch c {
	case "", "walk_in", "phone", "whatsapp", "website", "referral", "exhibition", "field", "other":
		return true
	}
	return false
}

func validateOrigin(p Profile) error {
	if !validChannel(p.Channel) {
		return fmt.Errorf("%w: channel %q not in catalogue", ErrInvalid, p.Channel)
	}
	if err := textlimit.Chars("campaign", p.Campaign, campaignMax); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

// ----- Merge ----------------------------------------------------------------

// The refusals of a merge and of a write on a merged lead.
var (
	ErrMerged              = errs.New(errs.KindConflict, "crm_lead", "lead was merged into another lead")
	ErrMergeLoserConverted = errs.New(errs.KindConflict, "crm_lead", "a converted lead cannot be merged away")
)

// MergeInto folds this lead, a duplicate, into winner: it becomes [StageMerged] and takes no further change.
func (l *CrmLead) MergeInto(winner ID, by string, now time.Time) error {
	if err := validateUUIDString("merged-by membership id", strings.TrimSpace(by)); err != nil {
		return err
	}
	if winner.IsZero() || winner == l.id {
		return fmt.Errorf("%w: a lead is merged into another lead", ErrInvalid)
	}
	switch l.stage {
	case StageMerged:
		return ErrMerged
	case StageConverted:
		return ErrMergeLoserConverted
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	l.stage = StageMerged
	l.mergedInto, l.mergedAt = winner, now
	l.recordEvent(MergedEvent{LoserID: l.id, WinnerID: winner, TenantID: l.tenantID, MergedByMembershipID: by, At: now})
	return nil
}

// MergedInto is the lead this one was merged into; zero when it was not merged.
func (l *CrmLead) MergedInto() ID { return l.mergedInto }

// MergedAt is when the lead was merged; zero when it was not.
func (l *CrmLead) MergedAt() time.Time { return l.mergedAt }

// ----- Undo conversion ------------------------------------------------------

// conversionUndoDays is how many company days after the conversion it can still be undone.
const conversionUndoDays = 7

// The refusals of an undo, and why the books kept the customer.
var (
	ErrNotConverted          = errs.New(errs.KindConflict, "crm_lead", "lead is not converted")
	ErrConversionTooOld      = errs.New(errs.KindConflict, "crm_lead", "conversion is too old to undo")
	ErrConversionUndoPending = errs.New(errs.KindConflict, "crm_lead", "an undo of this conversion is already pending")
)

// RequestConversionUndo asks Orders to give the customer back: the lead stays converted until
// [CrmLead.CompleteConversionUndo] or [CrmLead.FailConversionUndo] answers.
func (l *CrmLead) RequestConversionUndo(by string, now time.Time) error {
	if err := validateUUIDString("undone-by membership id", strings.TrimSpace(by)); err != nil {
		return err
	}
	if l.stage != StageConverted {
		return fmt.Errorf("%w: stage=%s", ErrNotConverted, l.stage)
	}
	if !l.conversionUndoRequestedAt.IsZero() {
		return ErrConversionUndoPending
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	if expiry.BusinessDay(now, companyOffset()).After(l.lastUndoDay()) {
		return ErrConversionTooOld
	}
	l.conversionUndoRequestedAt, l.conversionUndoFailedReason = now, ""
	l.recordEvent(ConversionUndoRequestedEvent{LeadID: l.id, TenantID: l.tenantID, RequestedByMembershipID: by, At: now})
	return nil
}

// ConversionUndoUntil is the last company day an undo may be asked for; zero when none may be asked for:
// the lead is not converted, or an undo already waits for Orders.
func (l *CrmLead) ConversionUndoUntil() time.Time {
	if l.stage != StageConverted || !l.conversionUndoRequestedAt.IsZero() {
		return time.Time{}
	}
	return l.lastUndoDay()
}

func (l *CrmLead) lastUndoDay() time.Time {
	return expiry.BusinessDay(l.convertedAt, companyOffset()).AddDate(0, 0, conversionUndoDays)
}

func companyOffset() int { return commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes }

// CompleteConversionUndo returns the lead to the stage it was converted from. A lead with no pending
// undo is left alone (a redelivered answer) and reports false.
func (l *CrmLead) CompleteConversionUndo(by string, now time.Time) bool {
	if l.stage != StageConverted || l.conversionUndoRequestedAt.IsZero() {
		return false
	}
	back := l.convertedFrom
	if back == "" { // converted before the stage was remembered
		back = StageNegotiation
	}
	l.stage = back
	l.convertedAt, l.convertedByMembershipID, l.convertedFrom = time.Time{}, "", ""
	l.conversionUndoRequestedAt = time.Time{}
	l.recordEvent(ConversionUndoneEvent{LeadID: l.id, TenantID: l.tenantID, ToStage: back, UndoneByMembershipID: by, At: now})
	return true
}

// FailConversionUndo keeps the conversion and records why. No pending undo = false.
func (l *CrmLead) FailConversionUndo(reason string) bool {
	if l.conversionUndoRequestedAt.IsZero() {
		return false
	}
	l.conversionUndoRequestedAt, l.conversionUndoFailedReason = time.Time{}, reason
	return true
}

// ConvertedFrom is the stage a converted lead was converted from; "" otherwise.
func (l *CrmLead) ConvertedFrom() Stage { return l.convertedFrom }

// ConversionUndoRequestedAt is when a pending undo was asked for; zero when none is.
func (l *CrmLead) ConversionUndoRequestedAt() time.Time { return l.conversionUndoRequestedAt }

// ConversionUndoFailedReason is why the last undo was refused; "" when it was not.
func (l *CrmLead) ConversionUndoFailedReason() string { return l.conversionUndoFailedReason }

// Repoint moves a lead already merged into another to the lead that one was merged into, so every
// merged lead names the surviving lead.
func (l *CrmLead) Repoint(winner ID) bool {
	if l.stage != StageMerged || l.mergedInto == winner {
		return false
	}
	l.mergedInto = winner
	return true
}

// IsIndianMobile reports whether s is +91 followed by ten digits, the shape every CRM phone takes.
func IsIndianMobile(s string) bool { return isValidIndianMobile(s) }
