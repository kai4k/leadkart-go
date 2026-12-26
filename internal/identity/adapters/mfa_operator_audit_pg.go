package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/pg"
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
	return addMfaOperatorAudit(ctx, tx, audit.ActionMfaServerReset, r.At, audit.NewPayload(audit.MfaServerReset{
		FactorID: r.FactorID, PersonID: r.PersonID, Reason: r.Reason, Source: "cmd/mfa-reset",
	}))
}

// addMfaOperatorAudit writes the audit row of an operator command on one factor: no actor, no company;
// never the secret.
func addMfaOperatorAudit(ctx context.Context, tx pgx.Tx, action string, at time.Time, payload audit.Payload) error {
	err := audit.Insert(audit.Entry{Action: action, UserID: uuid.Nil, TenantID: uuid.Nil, OccurredAtUTC: at, Succeeded: true, Payload: payload},
		func(query string, args ...any) error {
			_, err := tx.Exec(ctx, query, args...)
			return err
		})
	if err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	return nil
}
