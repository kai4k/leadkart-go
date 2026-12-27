package httpanswer

import "net/http"

// WriteImpersonationRefused answers an impersonation session that may not do this. It is the only
// writer of the code.
func WriteImpersonationRefused(w http.ResponseWriter) {
	WriteProblem(w, http.StatusForbidden, "impersonation_not_allowed", "not available during an impersonation session")
}
