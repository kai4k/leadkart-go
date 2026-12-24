package ports

// Closed catalogue of error codes the exports HTTP layer emits. Wire-stable.
const (
	errCodeExportNotFound = "export_not_found"
	errCodeExportNotReady = "export_not_ready"
	errCodeExportExpired  = "export_expired"
	errCodeForbidden      = "forbidden"
	errCodeInternalError  = "internal_error"
)
