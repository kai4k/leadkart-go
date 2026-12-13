package bulkimport

import (
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
)

// Start is what [CheckStart] checks of one chunk of a per-row kind.
type Start struct {
	Actor     Actor
	ImportID  uuid.UUID
	DryRun    bool
	Retry     bool
	CommandID uuid.UUID
}

// CheckStart is what every per-row kind checks of a chunk before anything is read, in order: exactly
// one author (completeness.ErrAuthor), then a retry from the Import inbox names its import
// ([ErrRetryWithoutImport]), and a commit carries its command id ([ErrCommandIDRequired]). The port
// checks it before it spends the company's bulk budget (a refused chunk spends nothing), and the
// kind's command checks it again, because the Import inbox's retry reaches the command without a
// port (and spends nothing: it runs inside the inbox's command).
func CheckStart(s Start) error {
	m := ""
	if s.Actor.MembershipID != uuid.Nil {
		m = s.Actor.MembershipID.String()
	}
	if err := completeness.CheckAuthor(m, s.Actor.OperatorPersonID); err != nil {
		return err
	}
	switch {
	case s.Retry && s.ImportID == uuid.Nil:
		return ErrRetryWithoutImport
	case s.Retry:
		return nil
	case !s.DryRun && s.CommandID == uuid.Nil:
		return ErrCommandIDRequired
	}
	return nil
}
