package exportrequest

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Event is the sealed marker every domain event satisfies.
type Event interface{ isExportEvent() }

// RequestedEvent fires when a member asks for a file.
type RequestedEvent struct {
	ExportID ID
	TenantID tenancy.ID
	At       time.Time
}

// ReadyEvent fires when the whole file is stored.
type ReadyEvent struct {
	ExportID     ID
	TenantID     tenancy.ID
	MembershipID string
	Name         string
	Format       string
	FileName     string
	Rows         int
	At           time.Time
}

// FailedEvent fires when the job gives the request up.
type FailedEvent struct {
	ExportID     ID
	TenantID     tenancy.ID
	MembershipID string
	Name         string
	Format       string
	At           time.Time
}

func (RequestedEvent) isExportEvent() {}
func (ReadyEvent) isExportEvent()     {}
func (FailedEvent) isExportEvent()    {}
