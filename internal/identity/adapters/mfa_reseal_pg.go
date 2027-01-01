package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// ResealMfaFactors moves every unrevoked factor sealed under another key than box's front key to the
// front key (review sec1 I2, run by cmd/mfa-keys): one transaction per factor, under its row lock,
// with its mfa_keys.factor_resealed audit row. It answers how many moved; on an error the factors moved
// before it stay moved.
func ResealMfaFactors(ctx context.Context, r *MfaRepositoryPG, box mfa.SecretBox, reason string, now func() time.Time) (int, error) {
	factorIDs, err := r.ListIDsSealedOutside(ctx, box.FrontKeyID())
	if err != nil {
		return 0, err
	}
	moved := 0
	for _, id := range factorIDs {
		if err := ctx.Err(); err != nil {
			return moved, err
		}
		// WithinTx puts the transaction in ctx, so UpdateByID joins it and the audit row commits with the factor.
		err := r.tx.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
			tx, _ := pg.TxFromContext(ctx)
			return r.UpdateByID(ctx, id, func(f *mfa.Factor) (bool, error) {
				from := f.KeyID()
				changed, err := f.Reseal(box)
				if err != nil || !changed {
					return false, err
				}
				return true, auditReseal(ctx, tx, f, from, reason, now())
			})
		})
		if err != nil {
			return moved, fmt.Errorf("reseal factor %s: %w", id, err)
		}
		moved++
	}
	return moved, nil
}

func auditReseal(ctx context.Context, tx pgx.Tx, f *mfa.Factor, from, reason string, at time.Time) error {
	return addMfaOperatorAudit(ctx, tx, audit.ActionMfaFactorResealed, at, audit.NewPayload(audit.MfaFactorResealed{
		FactorID: string(f.ID()), PersonID: f.PersonID(), FromKey: from, ToKey: f.KeyID(), Reason: reason, Source: "cmd/mfa-keys",
	}))
}
