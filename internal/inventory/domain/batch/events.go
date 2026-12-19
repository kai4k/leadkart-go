package batch

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// Event is the SEALED marker interface for batch domain events.
type Event interface {
	isBatchEvent()
}

// The ways a batch comes to exist (Registered.Source). Closed list: the wire names them.
const (
	SourceManual = "manual" // added by hand ([New])
	SourceImport = "import" // landed by a workbook import ([NewImported])
)

// Registered fires when a batch comes to exist, on either path ([New] and [NewImported]). ActorID is
// the adding membership (zero when a LeadKart operator imported it). Origin is the import and source
// key an imported batch carries; zero for one made by hand. OpeningQty is the stock the batch holds
// when it is persisted: [Batch.PullEvents] stamps it, so it holds only when the events are pulled
// after the opening stock was taken. Every path does that: the batch is built and receives its opening
// stock ([receiving.Receive], or [Batch.ApplyMovement]) before a repository saves it and pulls.
type Registered struct {
	BatchID    ID
	ProductID  product.ID
	TenantID   tenant.ID
	ActorID    membership.ID
	Source     string
	Origin     bulkimport.Origin
	OpeningQty int64
	At         time.Time
}

func (Registered) isBatchEvent() {}

// FilledEvent fires on [Batch.Fill] when the fill set at least one missing field. The wire
// counterpart is BatchFilledV1. Fields lists the filled field codes (FieldExpiryDate, ...).
type FilledEvent struct {
	BatchID   ID
	ProductID product.ID
	TenantID  tenant.ID
	ActorID   membership.ID
	Fields    []string
	At        time.Time
}

func (FilledEvent) isBatchEvent() {}

// CorrectedEvent fires on [Batch.Correct]. The wire counterpart is BatchCorrectedV1. ChangedFields
// lists the changed field codes (FieldExpiryDate, ...), sorted.
type CorrectedEvent struct {
	BatchID       ID
	ProductID     product.ID
	TenantID      tenant.ID
	ActorID       membership.ID
	ChangedFields []string
	Reason        string
	At            time.Time
}

func (CorrectedEvent) isBatchEvent() {}
