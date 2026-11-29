package integrationevents

import "time"

// The cheque register's events (design cheque-deposits-design.md). All TenantScoped. Tasks reacts
// to a Section 138 bounce and to a notice sent (a follow-up work item); Notifications tells the
// rep who owns the customer. Dates are the business day the thing happened (midnight UTC).

// ChequeRecordedV1 signals a cheque was logged.
type ChequeRecordedV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantID       string    `json:"tenant_id"`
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

// TenantIDString satisfies [TenantScoped].
func (e ChequeRecordedV1) TenantIDString() string { return e.TenantID }

// ChequeDepositedV1 signals a cheque was put to the bank (again, on a re-presentation).
type ChequeDepositedV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantID       string    `json:"tenant_id"`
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

// TenantIDString satisfies [TenantScoped].
func (e ChequeDepositedV1) TenantIDString() string { return e.TenantID }

// ChequeClearedV1 signals a deposited cheque became money (its payments are written).
type ChequeClearedV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantID       string    `json:"tenant_id"`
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

// TenantIDString satisfies [TenantScoped].
func (e ChequeClearedV1) TenantIDString() string { return e.TenantID }

// ChequeBouncedV1 signals the bank returned a cheque. S138Eligible starts the legal clock: the
// demand notice is due 30 days after MemoReceivedOn.
type ChequeBouncedV1 struct {
	ChequeID       string    `json:"cheque_id"`
	TenantID       string    `json:"tenant_id"`
	CustomerLeadID string    `json:"customer_lead_id"`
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

// TenantIDString satisfies [TenantScoped].
func (e ChequeBouncedV1) TenantIDString() string { return e.TenantID }

// ChequeNoticeSentV1 signals the Section 138 demand notice was recorded. When ServedOn is set the
// drawer has 15 days from it to pay, and the complaint window follows.
type ChequeNoticeSentV1 struct {
	ChequeID       string     `json:"cheque_id"`
	TenantID       string     `json:"tenant_id"`
	CustomerLeadID string     `json:"customer_lead_id"`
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

// TenantIDString satisfies [TenantScoped].
func (e ChequeNoticeSentV1) TenantIDString() string { return e.TenantID }

var (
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
