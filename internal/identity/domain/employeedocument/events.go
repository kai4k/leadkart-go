package employeedocument

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Added records that a document was attached.
type Added struct {
	TenantID tenancy.ID
	Member   memberid.ID
	ID       ID
	Kind     Kind
	At       time.Time
}

// Archived records that a document was archived.
type Archived struct {
	TenantID tenancy.ID
	Member   memberid.ID
	ID       ID
	Kind     Kind
	At       time.Time
}
