package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
)

// MfaServerResetAuditPG writes the audit row of cmd/mfa-reset ([command.MfaServerResetAuditor]).
type MfaServerResetAuditPG struct{}

var _ command.MfaServerResetAuditor = MfaServerResetAuditPG{}

// RecordMfaServerReset writes the row in the ambient transaction.
func (MfaServerResetAuditPG) RecordMfaServerReset(ctx context.Context, r command.MfaServerResetRecord) error {
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return errors.New("mfa server reset audit: no active transaction")
	}
	return addMfaOperatorAudit(ctx, db.New(tx), audit.ActionMfaServerReset, r.At, struct {
		FactorID string `json:"factor_id"`
		PersonID string `json:"person_id"`
		Reason   string `json:"reason"`
		Source   string `json:"source"`
	}{FactorID: r.FactorID, PersonID: r.PersonID, Reason: r.Reason, Source: "cmd/mfa-reset"})
}

// addMfaOperatorAudit writes the audit row of an operator command on one factor: no actor, no company.
func addMfaOperatorAudit(ctx context.Context, q *db.Queries, action string, at time.Time, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	id, err := pgconv.ParseUUID("audit id", ids.NewV7().String())
	if err != nil {
		return err
	}
	if err := q.AddMfaOperatorCommandAudit(ctx, db.AddMfaOperatorCommandAuditParams{
		ID: id, Action: action, OccurredAtUtc: pgconv.PgRequiredTimestamp(at), Payload: raw,
	}); err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}
