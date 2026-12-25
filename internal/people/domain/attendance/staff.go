package attendance

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Member is one member of the company, left ones included.
type Member struct {
	ID          string
	Name        string
	Designation string
	Department  string
	Status      string
	ReportsTo   string // empty when nobody
	JoinedAt    time.Time
	LeftAt      time.Time // zero while here
	JoinedOn    time.Time // the employment joining date; zero when not recorded
}

// Directory reads the company's members and their role ranks.
type Directory interface {
	Members(ctx context.Context, tenantID tenancy.ID) ([]Member, error)
	// Ranks answers each member's effective role rank; a smaller number is senior.
	Ranks(ctx context.Context, tenantID tenancy.ID, ids []string) (map[string]int, error)
}
