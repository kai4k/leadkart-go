package completeness

// The read shapes of GET /data-completeness (workbook importer, Task 12): what each module states
// about its own records' gaps. The Home composes them through its own ports (internal/home/app/query,
// design 2026-12-12 §4.9); each module answers them in its own adapters over its own tables, and the
// composition root hands them to the Home. Every read is read-only, takes the tenant explicitly and
// answers inside one tenant transaction.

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
