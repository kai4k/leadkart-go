//go:build integration

package adapters_test

import (
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// testOrigin is the provenance of one imported record: a fresh import and a source key of its own.
func testOrigin() bulkimport.Origin {
	return bulkimport.Origin{ImportID: uuid.New(), SourceKey: uuid.NewString()}
}
