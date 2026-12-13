// Package ports holds the imports module's inbound adapters: the import log's HTTP reads, the import
// inbox and, in subscribers/, the chunk-event handlers. Per ADR 0046 the wire shapes here are mirrored
// in api/openapi.yaml (ImportLogEntry, ListImportsResponse, InboxRowSummary, InboxRow, InboxChild,
// ListInboxResponse, InboxRowEditRequest, DismissInboxRowRequest); the route-spec drift test gates
// the routes.
package ports

import (
	"encoding/json"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
)

// ImportLogEntryDto is one import: who ran it (a member of the company, or LeadKart staff inside
// the operator scope), from which file, when, how many records it created and how many rows failed,
// and where it stands (running, done, stopped).
//
// LeadKart staff are named to the company as `by_support` and nothing more (ADR 0076: the operator's
// person id never leaves the platform); `operator_person_id` is answered to a platform operator only.
type ImportLogEntryDto struct {
	ID                string    `json:"id"`
	Kind              string    `json:"kind"`
	FileName          string    `json:"file_name"`
	ActorMembershipID string    `json:"actor_membership_id,omitzero"`
	BySupport         bool      `json:"by_support"`
	OperatorPersonID  string    `json:"operator_person_id,omitzero"`
	StartedAt         time.Time `json:"started_at"`
	UpdatedAt         time.Time `json:"updated_at"`
	CreatedCount      int       `json:"created_count"`
	FailedCount       int       `json:"failed_count"`
	Status            string    `json:"status"`
}

// ListImportsResponse is GET /api/v1/imports: newest first, keyset paged.
type ListImportsResponse struct {
	Imports    []ImportLogEntryDto `json:"imports"`
	HasMore    bool                `json:"has_more"`
	NextCursor string              `json:"next_cursor,omitzero"`
}

// InboxRowSummaryDto is one row of the Import inbox as the list answers it (ADR 0081): the row as it
// was held or last edited (payload, the kind's row as JSON), why it is to fix and the parent it waits
// for, how it was resolved (record_id, resolved_state) or dismissed (dismiss_reason), and its version
// (an edit or a dismissal names the version it read).
//
// Its last editor (ADR 0087), with edited_at: a member by edited_by_membership_id; LeadKart staff inside
// an impersonation session as edited_by_support, and by edited_by_operator_person_id to a platform operator only
// (ADR 0076). A row never edited names no editor.
type InboxRowSummaryDto struct {
	ID                       string              `json:"id"`
	ImportID                 string              `json:"import_id"`
	Kind                     string              `json:"kind"`
	SourceKey                string              `json:"source_key"`
	Status                   string              `json:"status"`
	Payload                  json.RawMessage     `json:"payload"`
	Reasons                  []bulkimport.Reason `json:"reasons"`
	WaitingFor               *bulkimport.Ref     `json:"waiting_for,omitzero"`
	RecordID                 string              `json:"record_id,omitzero"`
	ResolvedState            string              `json:"resolved_state,omitzero"`
	DismissReason            string              `json:"dismiss_reason,omitzero"`
	EditedAt                 time.Time           `json:"edited_at,omitzero"`
	EditedByMembershipID     string              `json:"edited_by_membership_id,omitzero"`
	EditedBySupport          bool                `json:"edited_by_support"`
	EditedByOperatorPersonID string              `json:"edited_by_operator_person_id,omitzero"`
	CreatedAt                time.Time           `json:"created_at"`
	UpdatedAt                time.Time           `json:"updated_at"`
	Version                  int64               `json:"version"`
}

// InboxRowDto is one row of the Import inbox as its own read, its edit and its dismissal answer it:
// the summary and the rows waiting (or that waited) for it.
type InboxRowDto struct {
	InboxRowSummaryDto
	WaitingChildren []InboxChildDto `json:"waiting_children"`
	// WaitingChildrenTotal counts every child the caller may see; waiting_children names the oldest 100
	// (final review M5).
	WaitingChildrenTotal int `json:"waiting_children_total"`
}

// InboxChildDto is a row waiting, or that waited, for another.
type InboxChildDto struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	SourceKey string `json:"source_key"`
	Status    string `json:"status"`
}

// ListInboxResponse is GET /api/v1/imports/inbox: newest first, keyset paged.
type ListInboxResponse struct {
	Items      []InboxRowSummaryDto `json:"items"`
	HasMore    bool                 `json:"has_more"`
	NextCursor string               `json:"next_cursor,omitzero"`
}

// InboxRowEditRequest is PATCH /api/v1/imports/inbox/{rowId}: the version the caller read and the edited row
// (one JSON object of strings; its source_key is the row's own, or on a keyless row the key it names).
type InboxRowEditRequest struct {
	Version *int64          `json:"version"`
	Payload json.RawMessage `json:"payload"`
}

// DismissInboxRowRequest is POST /api/v1/imports/inbox/{rowId}/dismiss: the version the caller read
// and why the row is dismissed (1 to 300 characters).
type DismissInboxRowRequest struct {
	Version *int64 `json:"version"`
	Reason  string `json:"reason"`
}

// TwinProblem is the 409 inbox_row_duplicate refusal: the RFC 9457 problem and twin_row_id, the open row
// the edit would repeat (the row to retry or dismiss instead).
type TwinProblem struct {
	httpanswer.Problem
	TwinRowID string `json:"twin_row_id"`
}
