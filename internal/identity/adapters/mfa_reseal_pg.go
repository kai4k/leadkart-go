package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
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
		err := r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, func(ctx context.Context, tx pgx.Tx) error {
			return r.UpdateByID(ctx, id, func(f *mfa.Factor) (bool, error) {
				from := f.KeyID()
				changed, err := f.Reseal(box)
				if err != nil || !changed {
					return false, err
				}
				return true, auditReseal(ctx, db.New(tx), f, from, reason, now())
			})
		})
		if err != nil {
			return moved, fmt.Errorf("reseal factor %s: %w", id, err)
		}
		moved++
	}
	return moved, nil
}

func auditReseal(ctx context.Context, q *db.Queries, f *mfa.Factor, from, reason string, at time.Time) error {
	return addMfaOperatorAudit(ctx, q, audit.ActionMfaFactorResealed, at, struct {
		FactorID string `json:"factor_id"`
		PersonID string `json:"person_id"`
		FromKey  string `json:"from_key_id"`
		ToKey    string `json:"to_key_id"`
		Reason   string `json:"reason"`
		Source   string `json:"source"`
	}{FactorID: string(f.ID()), PersonID: f.PersonID(), FromKey: from, ToKey: f.KeyID(), Reason: reason, Source: "cmd/mfa-keys"})
}
