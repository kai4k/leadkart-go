package ports

import "time"

// FileDto is one uploaded image's metadata; its bytes are GET /api/v1/files/{id}/contents.
type FileDto struct {
	ID          string    `json:"id"`
	Purpose     string    `json:"purpose"`
	ContentType string    `json:"content_type"`
	SizeBytes   int64     `json:"size_bytes"`
	Width       int       `json:"width"`
	Height      int       `json:"height"`
	SHA256      string    `json:"sha256"`
	CreatedAt   time.Time `json:"created_at"`
}

// CreatedDto is the answer of a create.
type CreatedDto struct {
	ID string `json:"id"`
}

// Stable error codes of the documents routes.
const (
	ErrCodeUnauthenticated  = "unauthenticated"
	ErrCodeForbidden        = "forbidden"
	ErrCodeInvalidID        = "invalid_id"
	ErrCodeValidationFailed = "validation_failed"
	ErrCodeFileNotFound     = "file_not_found"
	ErrCodeFileTooLarge     = "file_too_large"
	ErrCodeInternalError    = "internal_error"

	ErrCodeDocumentNotFound    = "document_not_found"
	ErrCodeDocumentNotReady    = "document_not_ready"
	ErrCodeRendererUnavailable = "renderer_unavailable"

	ErrCodeInvalidBody            = "invalid_body"
	ErrCodeShareLinkNotFound      = "share_link_not_found"
	ErrCodeAlreadyRevoked         = "already_revoked"
	ErrCodeSharedDocumentNotFound = "shared_document_not_found"
)

// CreatedShareLinkDto is a new share link. Token and Path are answered by the create and never again.
type CreatedShareLinkDto struct {
	ID        string    `json:"id"`
	Token     string    `json:"token"`
	Path      string    `json:"path"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ShareLinkDto is one share link; a name is empty when the platform operator acted.
type ShareLinkDto struct {
	ID            string     `json:"id"`
	Variant       string     `json:"variant"`
	ExpiresAt     time.Time  `json:"expires_at"`
	CreatedAt     time.Time  `json:"created_at"`
	CreatedByName string     `json:"created_by_name"`
	RevokedAt     *time.Time `json:"revoked_at,omitzero"`
	RevokeReason  string     `json:"revoke_reason,omitempty"`
	RevokedByName string     `json:"revoked_by_name,omitempty"`
}

// ShareLinkListDto is the newest links of one document, newest first; HasMore says older ones exist.
type ShareLinkListDto struct {
	Items   []ShareLinkDto `json:"items"`
	HasMore bool           `json:"has_more"`
}
