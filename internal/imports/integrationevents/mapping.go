package integrationevents

import "github.com/leadkart/leadkart-go/internal/common/bulkimport"

// ReleasedRowOf is a held row as a release carries it: its id and version, key and payload.
func ReleasedRowOf(v bulkimport.HeldRowView) ReleasedRow {
	return ReleasedRow{RowID: v.RowID, Version: v.Version, SourceKey: v.SourceKey, Payload: v.Payload}
}
