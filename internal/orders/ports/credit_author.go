package ports

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// creditAuthor is the real author of an orders money write, an author pair (plan 1's shape, owner rule "every write
// audited with its real author, Super Admin included"): the caller's membership in the company, or, for LeadKart staff
// working through an impersonation session (their membership is the platform's), the operator's person with no
// membership. Exactly one is set. Without claims, or with ids that do not parse, it answers 401 and false.
func creditAuthor(w http.ResponseWriter, r *http.Request) (membership.ID, string, bool) {
	a, ok := authn.ImportActor(r.Context())
	if !ok {
		httpanswer.WriteProblem(w, http.StatusUnauthorized, errCodeUnauthenticated, "")
		return "", "", false
	}
	if a.MembershipID == uuid.Nil {
		return "", a.OperatorPersonID.String(), true
	}
	return membership.ID(a.MembershipID.String()), "", true
}
