package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters/db"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/distribution"
)

// DistributionRepository is the pgx/sqlc-backed [distribution.Repository], and the reads and the pick log the routing of a new lead
// decides on ([command.RoutingFactsReader], [command.OpenLeadCounter], [command.PickRecorder], [command.PendingReminderChecker]).
// Tenant-scoped; every method joins the unit of work in ctx, so a routing is atomic with the lock it takes on the rules.
type DistributionRepository struct {
	tx *pg.Transactor
	q  *db.Queries
}

// NewDistributionRepository wires the repository.
func NewDistributionRepository(pool *pgxpool.Pool, tx *pg.Transactor) *DistributionRepository {
	return &DistributionRepository{tx: tx, q: db.New(pool)}
}

// ruleJSON is a rule as the rules column holds it.
type ruleJSON struct {
	Kind            string   `json:"kind"`
	PincodePrefixes []string `json:"pincode_prefixes,omitzero"`
	Districts       []string `json:"districts,omitzero"`
	States          []string `json:"states,omitzero"`
	Members         []string `json:"members"`
	Next            int      `json:"next"`
}

func encodeRules(r *distribution.Rules) ([]byte, error) {
	items := r.Items()
	out := make([]ruleJSON, 0, len(items))
	for _, it := range items {
		out = append(out, ruleJSON{
			Kind: string(it.Kind), PincodePrefixes: it.Match.PincodePrefixes, Districts: it.Match.Districts,
			States: it.Match.States, Members: it.Members, Next: it.Next,
		})
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("crm distribution repo: encode rules: %w", err)
	}
	return b, nil
}

func rowToRules(tenantID tenancy.ID, row db.CrmDistributionRule) (*distribution.Rules, error) {
	var in []ruleJSON
	if err := json.Unmarshal(row.Rules, &in); err != nil {
		return nil, fmt.Errorf("crm distribution repo: decode rules: %w", err)
	}
	items := make([]distribution.Rule, 0, len(in))
	for _, it := range in {
		items = append(items, distribution.Rule{
			Kind:    distribution.Kind(it.Kind),
			Match:   distribution.Match{PincodePrefixes: it.PincodePrefixes, Districts: it.Districts, States: it.States},
			Members: it.Members, Next: it.Next,
		})
	}
	var capOpen, firstCall *int
	if row.CapOpenLeads != nil {
		v := int(*row.CapOpenLeads)
		capOpen = &v
	}
	if row.FirstCallHours != nil {
		v := int(*row.FirstCallHours)
		firstCall = &v
	}
	fallback := ""
	if row.FallbackMembershipID.Valid {
		fallback = pgconv.UUIDFromPg(row.FallbackMembershipID).String()
	}
	return distribution.UnmarshalFromDB(tenantID, items, capOpen, fallback, firstCall, row.Version,
		pgconv.TimeFromPg(row.UpdatedAt), pgconv.UUIDFromPg(row.UpdatedByMembershipID).String()), nil
}

func optInt32(v *int) *int32 {
	if v == nil {
		return nil
	}
	n := int32(*v) //nolint:gosec // bounded by the aggregate's limits
	return &n
}

func optUUID(s string) (pgtype.UUID, error) {
	if s == "" {
		return pgtype.UUID{}, nil
	}
	return pgconv.ParseUUID("membership id", s)
}

// Add stores a company's first rule set; it joins the unit of work in ctx.
func (r *DistributionRepository) Add(ctx context.Context, rules *distribution.Rules) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.addOnTx(ctx, tx, rules)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(rules.TenantID()), func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, rules)
	})
}

func (r *DistributionRepository) addOnTx(ctx context.Context, tx pgx.Tx, rules *distribution.Rules) error {
	tid, err := pgconv.ParseUUID("tenant id", rules.TenantID().String())
	if err != nil {
		return fmt.Errorf("crm distribution repo: %w", err)
	}
	by, err := pgconv.ParseUUID("membership id", rules.UpdatedByMembershipID())
	if err != nil {
		return fmt.Errorf("crm distribution repo: %w", err)
	}
	fb, err := optUUID(rules.FallbackMembershipID())
	if err != nil {
		return fmt.Errorf("crm distribution repo: %w", err)
	}
	body, err := encodeRules(rules)
	if err != nil {
		return err
	}
	n, err := r.q.WithTx(tx).InsertDistributionRules(ctx, db.InsertDistributionRulesParams{
		TenantID: tid, Rules: body, CapOpenLeads: optInt32(rules.CapOpenLeads()), FallbackMembershipID: fb,
		FirstCallHours: optInt32(rules.FirstCallHours()), Version: rules.Version(),
		UpdatedAt: pgconv.PgRequiredTimestamp(rules.UpdatedAt()), UpdatedByMembershipID: by,
	})
	if err != nil {
		return fmt.Errorf("crm distribution repo: insert: %w", err)
	}
	if n == 0 {
		return distribution.ErrExists
	}
	return nil
}

// UpdateByID loads the company's rules (the company is their id) under a row lock, runs fn and stores them when fn answers true;
// it joins the unit of work in ctx.
func (r *DistributionRepository) UpdateByID(ctx context.Context, tenantID tenancy.ID, fn func(*distribution.Rules) (bool, error)) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.updateOnTx(ctx, tx, tenantID, fn)
	}
	return r.tx.WithinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		return r.updateOnTx(ctx, tx, tenantID, fn)
	})
}

func (r *DistributionRepository) updateOnTx(ctx context.Context, tx pgx.Tx, tenantID tenancy.ID, fn func(*distribution.Rules) (bool, error)) error {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return fmt.Errorf("crm distribution repo: %w", err)
	}
	q := r.q.WithTx(tx)
	row, err := q.LockDistributionRules(ctx, tid)
	if errors.Is(err, pgx.ErrNoRows) {
		return distribution.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("crm distribution repo: lock: %w", err)
	}
	rules, err := rowToRules(tenantID, row)
	if err != nil {
		return err
	}
	changed, err := fn(rules)
	if err != nil || !changed {
		return err
	}
	by, err := pgconv.ParseUUID("membership id", rules.UpdatedByMembershipID())
	if err != nil {
		return fmt.Errorf("crm distribution repo: %w", err)
	}
	fb, err := optUUID(rules.FallbackMembershipID())
	if err != nil {
		return fmt.Errorf("crm distribution repo: %w", err)
	}
	body, err := encodeRules(rules)
	if err != nil {
		return err
	}
	if err := q.UpdateDistributionRules(ctx, db.UpdateDistributionRulesParams{
		TenantID: tid, Rules: body, CapOpenLeads: optInt32(rules.CapOpenLeads()), FallbackMembershipID: fb,
		FirstCallHours: optInt32(rules.FirstCallHours()), Version: rules.Version(),
		UpdatedAt: pgconv.PgRequiredTimestamp(rules.UpdatedAt()), UpdatedByMembershipID: by,
	}); err != nil {
		return fmt.Errorf("crm distribution repo: update: %w", err)
	}
	return nil
}

// GetByTenant reads the company's rules.
func (r *DistributionRepository) GetByTenant(ctx context.Context, tenantID tenancy.ID) (*distribution.Rules, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm distribution repo: %w", err)
	}
	var out *distribution.Rules
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetDistributionRules(ctx, tid)
		if errors.Is(err, pgx.ErrNoRows) {
			return distribution.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("crm distribution repo: get: %w", err)
		}
		out, err = rowToRules(tenantID, row)
		return err
	})
	return out, err
}

// RecordPick records what the rules decided for a lead; false when the lead was decided before.
func (r *DistributionRepository) RecordPick(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, pick *distribution.Pick, at time.Time) (bool, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return false, fmt.Errorf("crm distribution repo: %w", err)
	}
	lid, err := pgconv.ParseUUID("lead id", leadID.String())
	if err != nil {
		return false, fmt.Errorf("crm distribution repo: %w", err)
	}
	arg := db.InsertDistributionPickParams{TenantID: tid, LeadID: lid, PickedAt: pgconv.PgRequiredTimestamp(at)}
	if pick != nil {
		if arg.Member, err = pgconv.ParseUUID("membership id", pick.Member); err != nil {
			return false, fmt.Errorf("crm distribution repo: %w", err)
		}
		idx := int32(pick.RuleIndex) //nolint:gosec // bounded by the rule limits
		arg.RuleIndex = &idx
	}
	var n int64
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		n, err = r.q.WithTx(tx).InsertDistributionPick(ctx, arg)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("crm distribution repo: record pick: %w", err)
	}
	return n == 1, nil
}

// ReleasePick frees the member's pick for a lead; released is false when the pick is not that member's.
func (r *DistributionRepository) ReleasePick(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, member string) ([]string, bool, error) {
	ids, err := pgconv.ParseUUIDs("id", []string{tenantID.String(), leadID.String(), member})
	if err != nil {
		return nil, false, fmt.Errorf("crm distribution repo: %w", err)
	}
	var rows [][]pgtype.UUID
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = r.q.WithTx(tx).ReleaseDistributionPick(ctx, db.ReleaseDistributionPickParams{TenantID: ids[0], LeadID: ids[1], Member: ids[2]})
		return err
	})
	if err != nil {
		return nil, false, fmt.Errorf("crm distribution repo: release pick: %w", err)
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	out := make([]string, len(rows[0]))
	for i, u := range rows[0] {
		out[i] = u.String()
	}
	return out, true, nil
}

// RepickLead gives a released lead its next pick.
func (r *DistributionRepository) RepickLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID, pick distribution.Pick, at time.Time) error {
	ids, err := pgconv.ParseUUIDs("id", []string{tenantID.String(), leadID.String(), pick.Member})
	if err != nil {
		return fmt.Errorf("crm distribution repo: %w", err)
	}
	idx := int32(pick.RuleIndex) //nolint:gosec // bounded by the rule limits
	err = r.tx.JoinTxPgxTenant(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return r.q.WithTx(tx).RepickDistributionLead(ctx, db.RepickDistributionLeadParams{
			TenantID: ids[0], LeadID: ids[1], Member: ids[2], RuleIndex: idx, PickedAt: pgconv.PgRequiredTimestamp(at),
		})
	})
	if err != nil {
		return fmt.Errorf("crm distribution repo: repick: %w", err)
	}
	return nil
}

// OpenLeads counts the open leads each member holds.
func (r *DistributionRepository) OpenLeads(ctx context.Context, tenantID tenancy.ID, members []string) (map[string]int, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return nil, fmt.Errorf("crm distribution repo: %w", err)
	}
	ms, err := pgconv.ParseUUIDs("membership id", members)
	if err != nil {
		return nil, fmt.Errorf("crm distribution repo: %w", err)
	}
	out := make(map[string]int, len(members))
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := r.q.WithTx(tx).CountOpenLeadsByMember(ctx, db.CountOpenLeadsByMemberParams{TenantID: tid, Members: ms})
		if err != nil {
			return err
		}
		for _, row := range rows {
			out[pgconv.UUIDFromPg(row.Member).String()] = int(row.OpenLeads)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("crm distribution repo: open leads: %w", err)
	}
	return out, nil
}

// RoutingFacts reads what the rules and the guards decide on.
func (r *DistributionRepository) RoutingFacts(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) (command.RoutingFacts, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return command.RoutingFacts{}, fmt.Errorf("crm distribution repo: %w", err)
	}
	lid, err := pgconv.ParseUUID("lead id", leadID.String())
	if err != nil {
		return command.RoutingFacts{}, fmt.Errorf("crm distribution repo: %w", err)
	}
	var out command.RoutingFacts
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).GetLeadRoutingFacts(ctx, db.GetLeadRoutingFactsParams{TenantID: tid, LeadID: lid})
		if errors.Is(err, pgx.ErrNoRows) {
			return command.ErrLeadNotFound
		}
		if err != nil {
			return err
		}
		out = command.RoutingFacts{
			Facts:         distribution.LeadFacts{Pincode: row.Pincode, District: row.District, StateCode: row.StateCode},
			Assigned:      row.AssigneeMembershipID.Valid,
			Lost:          row.Stage == "lost",
			Called:        row.LastContactedAt.Valid,
			AwaitingOwner: row.AwaitingOwner,
		}
		return nil
	})
	if errors.Is(err, command.ErrLeadNotFound) {
		return command.RoutingFacts{}, err
	}
	if err != nil {
		return command.RoutingFacts{}, fmt.Errorf("crm distribution repo: routing facts: %w", err)
	}
	return out, nil
}

// HasPendingForLead says whether the lead holds a pending reminder of any type.
func (r *DistributionRepository) HasPendingForLead(ctx context.Context, tenantID tenancy.ID, leadID crmlead.ID) (bool, error) {
	tid, err := pgconv.ParseUUID("tenant id", tenantID.String())
	if err != nil {
		return false, fmt.Errorf("crm distribution repo: %w", err)
	}
	lid, err := pgconv.ParseUUID("lead id", leadID.String())
	if err != nil {
		return false, fmt.Errorf("crm distribution repo: %w", err)
	}
	var has bool
	err = r.tx.JoinTxPgxTenant(ctx, tenancy.ID(tenantID), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		has, err = r.q.WithTx(tx).LeadHasPendingReminder(ctx, db.LeadHasPendingReminderParams{TenantID: tid, LeadID: lid})
		return err
	})
	if err != nil {
		return false, fmt.Errorf("crm distribution repo: pending reminder: %w", err)
	}
	return has, nil
}
