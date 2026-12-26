package pg

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrCommandRepeated is the commit refusal of a transaction whose command key is already taken.
var ErrCommandRepeated = errors.New("pg: this command has already been committed")

// ErrCommandSecondWrite is the commit refusal of a second writing transaction under one command key: a
// stop between the two would leave a command that a resend is refused to finish (ADR 0031).
var ErrCommandSecondWrite = errors.New("pg: a command under a command key writes in one transaction only")

// CommandClaim is the command key of one request. The writing transaction the [Transactor] commits
// under it inserts the key, so the key and the business rows commit or roll back together. There is one
// such transaction: a second one is refused.
type CommandClaim struct {
	Scope string
	ID    uuid.UUID

	held, repeated, secondWrite atomic.Bool
}

// Held reports that this request's own commit took the key.
func (c *CommandClaim) Held() bool { return c.held.Load() }

// Repeated reports that a commit of this request was refused because another request holds the key.
func (c *CommandClaim) Repeated() bool { return c.repeated.Load() }

type commandClaimKey struct{}

// SecondWriteRefused reports that a second writing transaction of this request was refused.
func (c *CommandClaim) SecondWriteRefused() bool { return c.secondWrite.Load() }

// WithCommandClaim makes every transaction committed under ctx answer to the claim.
func WithCommandClaim(ctx context.Context, c *CommandClaim) context.Context {
	return context.WithValue(ctx, commandClaimKey{}, c)
}

// claimCommand runs just before a commit and answers what to call once the commit succeeds.
// A second request with the same key waits here for the first one's transaction to end.
func claimCommand(ctx context.Context, tx pgx.Tx) (committed func(), err error) {
	none := func() {}
	c, ok := ctx.Value(commandClaimKey{}).(*CommandClaim)
	if !ok {
		return none, nil
	}
	// Sticky: a later transaction of a refused request must not commit either.
	if c.Repeated() {
		return none, ErrCommandRepeated
	}
	var wrote bool
	if err := tx.QueryRow(ctx, `SELECT pg_current_xact_id_if_assigned() IS NOT NULL`).Scan(&wrote); err != nil {
		return none, fmt.Errorf("pg: command key: %w", err)
	}
	if !wrote {
		return none, nil // a read takes no key
	}
	if c.Held() {
		c.secondWrite.Store(true)
		return none, ErrCommandSecondWrite
	}
	tag, err := tx.Exec(ctx, `INSERT INTO common.command_keys (scope, command_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, c.Scope, c.ID)
	if err != nil {
		return none, fmt.Errorf("pg: command key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		c.repeated.Store(true)
		return none, ErrCommandRepeated
	}
	return func() { c.held.Store(true) }, nil
}
