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
)
