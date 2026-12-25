package integrationevents

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/people/domain/dailyreport"
	"github.com/leadkart/leadkart-go/internal/people/domain/perfreview"
)

// DailyReportSubmittedV1 says a member sent a day's report for review.
type DailyReportSubmittedV1 struct {
	TenantIDClaim       uuid.UUID  `json:"tenant_id"`
	DailyReportID       uuid.UUID  `json:"daily_report_id"`
	MembershipID        uuid.UUID  `json:"membership_id"`
	BusinessDate        string     `json:"business_date"`
	ManagerMembershipID *uuid.UUID `json:"manager_membership_id,omitzero"`
	OccurredAtUTC       time.Time  `json:"occurred_at_utc"`
}

// DailyReportApprovedV1 says a report was accepted.
type DailyReportApprovedV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	DailyReportID  uuid.UUID `json:"daily_report_id"`
	MembershipID   uuid.UUID `json:"membership_id"`
	BusinessDate   string    `json:"business_date"`
	ByMembershipID uuid.UUID `json:"by_membership_id"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// DailyReportReturnedV1 says a report was sent back.
type DailyReportReturnedV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	DailyReportID  uuid.UUID `json:"daily_report_id"`
	MembershipID   uuid.UUID `json:"membership_id"`
	BusinessDate   string    `json:"business_date"`
	ByMembershipID uuid.UUID `json:"by_membership_id"`
	Comment        string    `json:"comment"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// DailyReportDueV1 says a member's report for the day is due and not sent.
type DailyReportDueV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	MembershipID  uuid.UUID `json:"membership_id"`
	BusinessDate  string    `json:"business_date"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// PerformanceReviewSharedV1 says a monthly review was shown to its member.
type PerformanceReviewSharedV1 struct {
	TenantIDClaim        uuid.UUID `json:"tenant_id"`
	ReviewID             uuid.UUID `json:"review_id"`
	MembershipID         uuid.UUID `json:"membership_id"`
	ReviewerMembershipID uuid.UUID `json:"reviewer_membership_id"`
	PeriodMonth          string    `json:"period_month"`
	OccurredAtUTC        time.Time `json:"occurred_at_utc"`
}

// PerformanceReviewAcknowledgedV1 says the member acknowledged it.
type PerformanceReviewAcknowledgedV1 struct {
	TenantIDClaim        uuid.UUID `json:"tenant_id"`
	ReviewID             uuid.UUID `json:"review_id"`
	MembershipID         uuid.UUID `json:"membership_id"`
	ReviewerMembershipID uuid.UUID `json:"reviewer_membership_id"`
	PeriodMonth          string    `json:"period_month"`
	OccurredAtUTC        time.Time `json:"occurred_at_utc"`
}

// Topic is the wire alias.
func (DailyReportSubmittedV1) Topic() string { return "people.daily_report_submitted.v1" }

// OccurredAt is when it happened.
func (e DailyReportSubmittedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e DailyReportSubmittedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Topic is the wire alias.
func (DailyReportApprovedV1) Topic() string { return "people.daily_report_approved.v1" }

// OccurredAt is when it happened.
func (e DailyReportApprovedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e DailyReportApprovedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Topic is the wire alias.
func (DailyReportReturnedV1) Topic() string { return "people.daily_report_returned.v1" }

// OccurredAt is when it happened.
func (e DailyReportReturnedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e DailyReportReturnedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Topic is the wire alias.
func (DailyReportDueV1) Topic() string { return "people.daily_report_due.v1" }

// OccurredAt is when it happened.
func (e DailyReportDueV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e DailyReportDueV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Topic is the wire alias.
func (PerformanceReviewSharedV1) Topic() string { return "people.performance_review_shared.v1" }

// OccurredAt is when it happened.
func (e PerformanceReviewSharedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e PerformanceReviewSharedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// Topic is the wire alias.
func (PerformanceReviewAcknowledgedV1) Topic() string {
	return "people.performance_review_acknowledged.v1"
}

// OccurredAt is when it happened.
func (e PerformanceReviewAcknowledgedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID is the owning company.
func (e PerformanceReviewAcknowledgedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_              = register(DailyReportSubmittedV1{})
	_ TenantScoped = DailyReportSubmittedV1{}
	_              = register(DailyReportApprovedV1{})
	_ TenantScoped = DailyReportApprovedV1{}
	_              = register(DailyReportReturnedV1{})
	_ TenantScoped = DailyReportReturnedV1{}
	_              = register(DailyReportDueV1{})
	_ TenantScoped = DailyReportDueV1{}
	_              = register(PerformanceReviewSharedV1{})
	_ TenantScoped = PerformanceReviewSharedV1{}
	_              = register(PerformanceReviewAcknowledgedV1{})
	_ TenantScoped = PerformanceReviewAcknowledgedV1{}
)

func fromReportEvent(d any) (Event, error) {
	switch e := d.(type) {
	case dailyreport.SubmittedEvent:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID), e.Member)
		if err != nil {
			return nil, err
		}
		manager, err := optionalID(e.Manager)
		if err != nil {
			return nil, err
		}
		return DailyReportSubmittedV1{
			TenantIDClaim: ids[0], DailyReportID: ids[1], MembershipID: ids[2], BusinessDate: e.Date.Format(time.DateOnly),
			ManagerMembershipID: manager, OccurredAtUTC: e.At,
		}, nil
	case dailyreport.ApprovedEvent:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID), e.Member, e.By)
		if err != nil {
			return nil, err
		}
		return DailyReportApprovedV1{
			TenantIDClaim: ids[0], DailyReportID: ids[1], MembershipID: ids[2], BusinessDate: e.Date.Format(time.DateOnly),
			ByMembershipID: ids[3], OccurredAtUTC: e.At,
		}, nil
	case dailyreport.ReturnedEvent:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID), e.Member, e.By)
		if err != nil {
			return nil, err
		}
		return DailyReportReturnedV1{
			TenantIDClaim: ids[0], DailyReportID: ids[1], MembershipID: ids[2], BusinessDate: e.Date.Format(time.DateOnly),
			ByMembershipID: ids[3], Comment: e.Comment, OccurredAtUTC: e.At,
		}, nil
	case dailyreport.DueEvent:
		ids, err := parseIDs(e.TenantID.String(), e.Member)
		if err != nil {
			return nil, err
		}
		return DailyReportDueV1{TenantIDClaim: ids[0], MembershipID: ids[1], BusinessDate: e.Date.Format(time.DateOnly), OccurredAtUTC: e.At}, nil
	case perfreview.SharedEvent:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID), e.Member, e.Reviewer)
		if err != nil {
			return nil, err
		}
		return PerformanceReviewSharedV1{
			TenantIDClaim: ids[0], ReviewID: ids[1], MembershipID: ids[2], ReviewerMembershipID: ids[3],
			PeriodMonth: e.Month.Format(time.DateOnly), OccurredAtUTC: e.At,
		}, nil
	case perfreview.AcknowledgedEvent:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID), e.Member, e.Reviewer)
		if err != nil {
			return nil, err
		}
		return PerformanceReviewAcknowledgedV1{
			TenantIDClaim: ids[0], ReviewID: ids[1], MembershipID: ids[2], ReviewerMembershipID: ids[3],
			PeriodMonth: e.Month.Format(time.DateOnly), OccurredAtUTC: e.At,
		}, nil
	default:
		return unknownEvent(d)
	}
}

func unknownEvent(d any) (Event, error) {
	panic(fmt.Sprintf("people integrationevents: unmapped domain event %T", d))
}
