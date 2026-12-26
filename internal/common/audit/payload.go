package audit

import "encoding/json"

// The audit feed is returned by the API, so no credential may ever be stored in it. A row's payload is
// therefore never free-form: it is one of the records below, and every member the trail can hold is
// declared in this file (TestArch_AuditPayloadsAreDeclared). Never declare a member that holds a
// credential.

// Payload is a row's jsonb. The zero Payload is SQL NULL; only [NewPayload] builds another.
type Payload struct{ json []byte }

// JSON is the payload as stored, nil for the zero Payload.
func (p Payload) JSON() []byte { return p.json }

// String is the payload as stored.
func (p Payload) String() string { return string(p.json) }

// Record is every shape a payload may have.
type Record interface {
	Write | ScopeAccess | Handled | MfaServerReset | MfaFactorResealed | SuperAdminCreated
}

// NewPayload is r as a row's payload.
func NewPayload[R Record](r R) Payload {
	b, err := json.Marshal(r)
	if err != nil { // no member of a Record can fail to marshal
		panic("audit: " + err.Error())
	}
	return Payload{json: b}
}

// Write is a write or export row: what the request was and how it was answered. Never a body, never a
// header value but the X-Command-Id and the scope reason.
type Write struct {
	Method       string            `json:"method"`
	Route        string            `json:"route"`
	PathIDs      map[string]string `json:"path_ids,omitzero"`
	Status       int               `json:"status"`
	Code         string            `json:"code,omitzero"`
	CommandID    string            `json:"command_id,omitzero"`
	MembershipID string            `json:"membership_id,omitzero"`
	// OperatorMembershipID is a foreign-scope write's operator membership (in the platform company).
	OperatorMembershipID string `json:"operator_membership_id,omitzero"`
	IsSuperUser          bool   `json:"is_super_user"`
	IsPlatform           bool   `json:"is_platform"`
	Reason               string `json:"reason,omitzero"`
	// Targets are the ids the handler vetted (authn.NoteWriteTarget).
	Targets map[string]string `json:"targets,omitzero"`
	// ClientSupplied names the ids the client chose (command_id, correlation_id): correlation hints,
	// never attribution (review AUD M-9).
	ClientSupplied []string `json:"client_supplied,omitzero"`
	// Stage is "before_routing" for a write the public chain refused before the mux (review AUD I-2).
	Stage string `json:"stage,omitzero"`
	// Suppressed, on a before-routing summary row, is how many more refused writes of the caller its
	// window left without a row (review AUD N-1).
	Suppressed int `json:"suppressed,omitzero"`
	// Format, Rows and Params are an export row's file (ADR 0092): the format, the rows that left and
	// the filters asked, never a free-text search.
	Format string            `json:"format,omitzero"`
	Rows   *int              `json:"rows,omitzero"`
	Params map[string]string `json:"params,omitzero"`
	// ExportRoute is the POST route that asked for a downloaded file (ADR 0094).
	ExportRoute string `json:"export_route,omitzero"`
}

// ScopeAccess is a platform operator's access to a company (ADR 0076).
type ScopeAccess struct {
	Method  string            `json:"method"`
	Route   string            `json:"route"`
	PathIDs map[string]string `json:"path_ids,omitzero"`
	Status  int               `json:"status"`
	Reason  string            `json:"reason"`
}

// Handled is a subscriber's row: the handler and what each delivery attempt changed.
type Handled struct {
	Handler  string    `json:"handler"`
	Attempts []Changes `json:"attempts"`
}

// Changes is what one attempt of a handler changed: ids only.
type Changes struct {
	Claimed []Claimed `json:"claimed,omitzero"`
	Linked  []Linked  `json:"linked,omitzero"`
	Refused []string  `json:"refused,omitzero"`
}

// Claimed is the customers one member was given.
type Claimed struct {
	MembershipID string   `json:"membership_id"`
	LeadIDs      []string `json:"lead_ids"`
}

// Linked is the products and batches linked to one supplier key.
type Linked struct {
	SupplierKey string   `json:"supplier_key"`
	ProductIDs  []string `json:"product_ids,omitzero"`
	BatchIDs    []string `json:"batch_ids,omitzero"`
}

// MfaServerReset is cmd/mfa-reset's row.
type MfaServerReset struct {
	FactorID string `json:"factor_id"`
	PersonID string `json:"person_id"`
	Reason   string `json:"reason"`
	Source   string `json:"source"`
}

// MfaFactorResealed is cmd/mfa-keys' row. The key ids name keys; they are not key material.
type MfaFactorResealed struct {
	FactorID string `json:"factor_id"`
	PersonID string `json:"person_id"`
	FromKey  string `json:"from_key_id"`
	ToKey    string `json:"to_key_id"`
	Reason   string `json:"reason"`
	Source   string `json:"source"`
}

// SuperAdminCreated is cmd/bootstrap's row: never the email or the password.
type SuperAdminCreated struct {
	PersonID     string `json:"person_id"`
	MembershipID string `json:"membership_id"`
	RoleID       string `json:"role_id"`
	Source       string `json:"source"`
}
