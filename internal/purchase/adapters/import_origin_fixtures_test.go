//go:build integration

package adapters_test

import (
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// anOrigin is the origin of an imported supplier: a fresh import and a key no other supplier carries.
func anOrigin() bulkimport.Origin {
	return bulkimport.Origin{ImportID: uuid.New(), SourceKey: uuid.NewString()}
}
