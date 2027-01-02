package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// The cheque register's events (design cheque-deposits-design.md). All TenantScoped. Tasks reacts
// to a Section 138 bounce and to a notice sent (a follow-up work item); Notifications tells the
// rep who owns the customer. Dates are the business day the thing happened (midnight UTC).

// ChequeRecordedV1 signals a cheque was logged.
type ChequeRecordedV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
	AmountPaise    int64     `json:"amount_paise"`
	PostDated      bool      `json:"post_dated"`
	RecordedAtUTC  time.Time `json:"recorded_at_utc"`
}

// TopicChequeRecordedV1 is the canonical wire alias.
const TopicChequeRecordedV1 = "orders.cheque_recorded.v1"

// Topic returns the canonical wire alias.
func (ChequeRecordedV1) Topic() string { return TopicChequeRecordedV1 }

// OccurredAt returns the domain timestamp.
func (e ChequeRecordedV1) OccurredAt() time.Time { return e.RecordedAtUTC }

// TenantID satisfies [TenantScoped].
func (e ChequeRecordedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ChequeDepositedV1 signals a cheque was put to the bank (again, on a re-presentation).
type ChequeDepositedV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
	Presentation   int       `json:"presentation"`
	DepositedAtUTC time.Time `json:"deposited_at_utc"`
}

// TopicChequeDepositedV1 is the canonical wire alias.
const TopicChequeDepositedV1 = "orders.cheque_deposited.v1"

// Topic returns the canonical wire alias.
func (ChequeDepositedV1) Topic() string { return TopicChequeDepositedV1 }

// OccurredAt returns the domain timestamp.
func (e ChequeDepositedV1) OccurredAt() time.Time { return e.DepositedAtUTC }

// TenantID satisfies [TenantScoped].
func (e ChequeDepositedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ChequeClearedV1 signals a deposited cheque became money (its payments are written).
type ChequeClearedV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
	AmountPaise    int64     `json:"amount_paise"`
	ClearedAtUTC   time.Time `json:"cleared_at_utc"`
}

// TopicChequeClearedV1 is the canonical wire alias.
const TopicChequeClearedV1 = "orders.cheque_cleared.v1"

// Topic returns the canonical wire alias.
func (ChequeClearedV1) Topic() string { return TopicChequeClearedV1 }

// OccurredAt returns the domain timestamp.
func (e ChequeClearedV1) OccurredAt() time.Time { return e.ClearedAtUTC }

// TenantID satisfies [TenantScoped].
func (e ChequeClearedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ChequeBouncedV1 signals the bank returned a cheque. S138Eligible starts the legal clock: the
// demand notice is due 30 days after MemoReceivedOn.
type ChequeBouncedV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
	// Presentation is the presentation that came back: (cheque, presentation) names this return, so a
	// second bounce of the same cheque has its own follow-ups.
	Presentation   int       `json:"presentation"`
	Reason         string    `json:"reason"`
	S138Eligible   bool      `json:"s138_eligible"`
	AmountPaise    int64     `json:"amount_paise"`
	MemoReceivedOn time.Time `json:"memo_received_on"`
	BouncedAtUTC   time.Time `json:"bounced_at_utc"`
	// RecordedByMembershipID recorded the return memo: Tasks gives the follow-up to them.
	RecordedByMembershipID string `json:"recorded_by_membership_id"`
	// AfterClearance is true when the cheque had already cleared: its payments were reversed.
	AfterClearance bool `json:"after_clearance"`
}

// TopicChequeBouncedV1 is the canonical wire alias.
const TopicChequeBouncedV1 = "orders.cheque_bounced.v1"

// Topic returns the canonical wire alias.
func (ChequeBouncedV1) Topic() string { return TopicChequeBouncedV1 }

// OccurredAt returns the domain timestamp.
func (e ChequeBouncedV1) OccurredAt() time.Time { return e.BouncedAtUTC }

// TenantID satisfies [TenantScoped].
func (e ChequeBouncedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ChequeNoticeSentV1 signals the Section 138 demand notice was recorded. When ServedOn is set the
// drawer has 15 days from it to pay, and the complaint window follows.
type ChequeNoticeSentV1 struct {
	ChequeID       string     `json:"cheque_id"`
	TenantIDClaim  uuid.UUID  `json:"tenant_id"`
	CustomerLeadID string     `json:"customer_lead_id"`
	Presentation   int        `json:"presentation"`
	SentOn         time.Time  `json:"sent_on"`
	ServedOn       *time.Time `json:"served_on"`
	// RecordedByMembershipID recorded the notice.
	RecordedByMembershipID string `json:"recorded_by_membership_id"`
}

// TopicChequeNoticeSentV1 is the canonical wire alias.
const TopicChequeNoticeSentV1 = "orders.cheque_notice_sent.v1"

// Topic returns the canonical wire alias.
func (ChequeNoticeSentV1) Topic() string { return TopicChequeNoticeSentV1 }

// OccurredAt returns the domain timestamp.
func (e ChequeNoticeSentV1) OccurredAt() time.Time { return e.SentOn }

// TenantID satisfies [TenantScoped].
func (e ChequeNoticeSentV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ChequeSettledV1 signals the drawer paid after the bounce of Presentation: its Section 138 clock
// stopped, so its legal follow-ups are done.
type ChequeSettledV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
	Presentation   int       `json:"presentation"`
	SettledOn      time.Time `json:"settled_on"`
	// RecordedByMembershipID recorded the settlement.
	RecordedByMembershipID string `json:"recorded_by_membership_id"`
}

// TopicChequeSettledV1 is the canonical wire alias.
const TopicChequeSettledV1 = "orders.cheque_settled.v1"

// Topic returns the canonical wire alias.
func (ChequeSettledV1) Topic() string { return TopicChequeSettledV1 }

// OccurredAt returns the domain timestamp.
func (e ChequeSettledV1) OccurredAt() time.Time { return e.SettledOn }

// TenantID satisfies [TenantScoped].
func (e ChequeSettledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ChequeSettlementUndoneV1 signals a settlement recorded by mistake was taken back: the bounce of Presentation is
// unpaid again, and its Section 138 clock runs from MemoReceivedOn as before.
type ChequeSettlementUndoneV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
	Presentation   int       `json:"presentation"`
	// Reason is why the bank returned the cheque.
	Reason         string     `json:"reason"`
	S138Eligible   bool       `json:"s138_eligible"`
	MemoReceivedOn time.Time  `json:"memo_received_on"`
	NoticeSentOn   *time.Time `json:"notice_sent_on"`
	NoticeServedOn *time.Time `json:"notice_served_on"`
	ComplaintFiled bool       `json:"complaint_filed"`
	UndoneAtUTC    time.Time  `json:"undone_at_utc"`
	// RecordedByMembershipID recorded the return memo: Tasks gives the follow-up to them.
	RecordedByMembershipID string `json:"recorded_by_membership_id"`
}

// TopicChequeSettlementUndoneV1 is the canonical wire alias.
const TopicChequeSettlementUndoneV1 = "orders.cheque_settlement_undone.v1"

// Topic returns the canonical wire alias.
func (ChequeSettlementUndoneV1) Topic() string { return TopicChequeSettlementUndoneV1 }

// OccurredAt returns the domain timestamp.
func (e ChequeSettlementUndoneV1) OccurredAt() time.Time { return e.UndoneAtUTC }

// TenantID satisfies [TenantScoped].
func (e ChequeSettlementUndoneV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ChequeRepresentedV1 signals a bounced cheque went back into hand to be presented again: the legal
// follow-ups of BouncedPresentation end (a new bounce of Presentation starts its own).
type ChequeRepresentedV1 struct {
	ChequeID            string    `json:"cheque_id"`
	TenantIDClaim       uuid.UUID `json:"tenant_id"`
	CustomerLeadID      string    `json:"customer_lead_id"`
	Presentation        int       `json:"presentation"`
	BouncedPresentation int       `json:"bounced_presentation"`
	RepresentedAtUTC    time.Time `json:"represented_at_utc"`
	// RecordedByMembershipID took the cheque back into hand.
	RecordedByMembershipID string `json:"recorded_by_membership_id"`
}

// TopicChequeRepresentedV1 is the canonical wire alias.
const TopicChequeRepresentedV1 = "orders.cheque_represented.v1"

// Topic returns the canonical wire alias.
func (ChequeRepresentedV1) Topic() string { return TopicChequeRepresentedV1 }

// OccurredAt returns the domain timestamp.
func (e ChequeRepresentedV1) OccurredAt() time.Time { return e.RepresentedAtUTC }

// TenantID satisfies [TenantScoped].
func (e ChequeRepresentedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// ChequeComplaintFiledV1 signals the Section 138 complaint of the bounce of Presentation was filed: its
// legal follow-ups are done.
type ChequeComplaintFiledV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
	Presentation   int       `json:"presentation"`
	FiledOn        time.Time `json:"filed_on"`
	// RecordedByMembershipID recorded the filing.
	RecordedByMembershipID string `json:"recorded_by_membership_id"`
}

// TopicChequeComplaintFiledV1 is the canonical wire alias.
const TopicChequeComplaintFiledV1 = "orders.cheque_complaint_filed.v1"

// Topic returns the canonical wire alias.
func (ChequeComplaintFiledV1) Topic() string { return TopicChequeComplaintFiledV1 }

// OccurredAt returns the domain timestamp.
func (e ChequeComplaintFiledV1) OccurredAt() time.Time { return e.FiledOn }

// TenantID satisfies [TenantScoped].
func (e ChequeComplaintFiledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = ChequeSettlementUndoneV1{}
	_              = register(ChequeSettlementUndoneV1{})
	_ TenantScoped = ChequeComplaintFiledV1{}
	_              = register(ChequeComplaintFiledV1{})
	_ TenantScoped = ChequeSettledV1{}
	_              = register(ChequeSettledV1{})
	_ TenantScoped = ChequeRepresentedV1{}
	_              = register(ChequeRepresentedV1{})
	_ TenantScoped = ChequeRecordedV1{}
	_              = register(ChequeRecordedV1{})
	_ TenantScoped = ChequeDepositedV1{}
	_              = register(ChequeDepositedV1{})
	_ TenantScoped = ChequeClearedV1{}
	_              = register(ChequeClearedV1{})
	_ TenantScoped = ChequeBouncedV1{}
	_              = register(ChequeBouncedV1{})
	_ TenantScoped = ChequeNoticeSentV1{}
	_              = register(ChequeNoticeSentV1{})
)
