package ports

import (
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/documents/domain/file"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
)

// authorOf is who uploaded: the caller's membership in the effective company, or, for LeadKart staff
// working in that company, the person behind the call ([authn.ImportActor]'s rule).
func authorOf(a bulkimport.Actor) file.Author {
	if a.MembershipID != uuid.Nil {
		return file.Author{MembershipID: membership.ID(a.MembershipID.String())}
	}
	return file.Author{OperatorPersonID: a.OperatorPersonID.String()}
}
