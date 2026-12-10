package completeness

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// The read contract of GET /data-completeness (workbook importer, Task 12): what each module states
// about its own records' gaps. The Home composes them; a module may neither read another's schema nor
// import it, so the interfaces live here, the modules implement them in their own adapters over their
// own tables, and the composition root hands them to the Home. Every method is read-only, takes the
// tenant explicitly and answers inside one tenant transaction.

// Total is how many records of a kind a company holds and how many of them miss at least one field.
type Total struct {
	Kind                Kind
	Records, Incomplete int64
}

// Count is how many records of a kind miss one field (a field of the kind's gap list, Fields): the rows
// the kind's list ?missing=<field> filter opens. For a batch field those are products (the products with
// a batch missing it), so two incomplete batches of one product count it once.
type Count struct {
	Kind    Kind
	Field   string
	Records int64
}

// Counter counts the gaps of the kinds a module owns: one [Total] per kind and one [Count] per gap
// field of the kind (a field no record misses may be left out). Its predicates mirror the domain's
// MissingFields rule, which the module's parity test holds equal.
type Counter interface {
	Counts(ctx context.Context, tenantID tenancy.ID) ([]Total, []Count, error)
}

// ToFixCounter counts the rows an import could not place that wait in the company's import inbox,
// open, per import kind (suppliers, products, ...); a kind with none is absent.
type ToFixCounter interface {
	ToFix(ctx context.Context, tenantID tenancy.ID) (map[string]int64, error)
}

// CompanyGapReader answers the gaps of the company's own profile (kind company), in the order its
// domain lists them.
type CompanyGapReader interface {
	CompanyGaps(ctx context.Context, tenantID tenancy.ID) ([]Gap, error)
}
