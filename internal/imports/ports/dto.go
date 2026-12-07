// Package ports holds the imports module's inbound adapters: the import log's HTTP reads and, in
// subscribers/, the chunk-event handlers. Per ADR 0046 the wire shapes here are mirrored in
// api/openapi.yaml (ImportLogEntry, ListImportsResponse); the route-spec drift test gates it.
package ports

import "time"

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
