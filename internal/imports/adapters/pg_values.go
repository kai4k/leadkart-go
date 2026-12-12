package adapters

import (
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/imports/domain/importlog"
)

// uuidString is p as a UUID string; "" when NULL.
func uuidString(p pgtype.UUID) string {
	if !p.Valid {
		return ""
	}
	return pgconv.UUIDFromPg(p).String()
}

// actorOf is the author stored as a membership or an operator person (zero when NULL).
func actorOf(membershipID, operatorPersonID pgtype.UUID) importlog.Actor {
	var a importlog.Actor
	if membershipID.Valid {
		a.MembershipID = membership.ID(pgconv.UUIDFromPg(membershipID).String())
	}
	if operatorPersonID.Valid {
		a.OperatorPersonID = importlog.PersonID(pgconv.UUIDFromPg(operatorPersonID).String())
	}
	return a
}
