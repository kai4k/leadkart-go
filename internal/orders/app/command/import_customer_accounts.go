package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// ImportCustomerAccountsCommand is one chunk of a customer_accounts import into TenantID; the port
// builds Actor (a member, or the operator of an impersonation session). Retry marks the retry of rows
// the Import inbox holds (the retry route, or the released-rows subscriber): the rows are then the held
// rows' payloads and the import is the one that held them, so Request carries neither.
type ImportCustomerAccountsCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportCustomerAccountRow]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	// ChunkID names the chunk of a retry the released-rows subscriber runs, derived from the release
	// event so a redelivery is the same chunk to the import log; zero mints one.
	ChunkID uuid.UUID
	// Released marks a retry the cascade runs: a row gone, closed, edited since or not the kind's row is
	// left in the inbox for its person and the others land.
	Released bool
}

// ImportCustomerAccountsHandler lands a customer_accounts chunk row by row (ADR 0081, design
// 2026-12-12 §4.3): each row names a customer by the source key its customers row (CRM) landed under,
// and becomes that customer's credit account, carrying the key itself. A customer not landed yet leaves
// the row to fix, waiting for it; the inbox's cascade lands it on retry. The chunk's one event feeds
// the import log and the Import inbox.
type ImportCustomerAccountsHandler struct {
	uow        pg.TenantUnitOfWork
	customers  CustomerKeyReader
	accounts   customeraccount.Repository
	held       HeldRowReader
	events     OutboxEnqueuer
	now        func() time.Time
	newChunkID func() uuid.UUID
}

// NewImportCustomerAccountsHandler wires the handler; every dependency is required.
func NewImportCustomerAccountsHandler(uow pg.TenantUnitOfWork, customers CustomerKeyReader, accounts customeraccount.Repository,
	held HeldRowReader, events OutboxEnqueuer, now func() time.Time, newChunkID func() uuid.UUID,
) ImportCustomerAccountsHandler {
	if uow == nil || customers == nil || accounts == nil || held == nil || events == nil || now == nil || newChunkID == nil {
		panic("command: NewImportCustomerAccountsHandler requires every dependency")
	}
	return ImportCustomerAccountsHandler{uow: uow, customers: customers, accounts: accounts, held: held, events: events,
		now: now, newChunkID: newChunkID}
}

// accountChunk is a chunk as the handler lands it, a retry's rows read from the inbox included.
type accountChunk struct {
	tenant    tenant.ID
	actor     bulkimport.Actor
	importID  uuid.UUID
	rows      []ImportCustomerAccountRow
	assume    map[bulkimport.Kind][]string
	dryRun    bool
	fileName  string
	lastChunk bool
	retry     *bulkimport.RetryOf
	refs      []bulkimport.RowRef
	chunkID   uuid.UUID
}

// Handle runs a dry run (reads only: every row's state), a commit (one tenant transaction: triage, the
// row rules, the parent customers, the accounts, one event) or a retry of held rows (the same, under
// the import that held them). A commit without a command id is [bulkimport.ErrCommandIDRequired]; a key
// another commit landed meanwhile is [bulkimport.ErrConflict]. A retry of a row that is missing, of
// another kind, closed or edited since is refused ([bulkimport.ErrHeldRowNotFound] and its kin).
func (h ImportCustomerAccountsHandler) Handle(ctx context.Context, cmd ImportCustomerAccountsCommand) (bulkimport.LandingResult, error) {
	c := accountChunk{tenant: cmd.TenantID, actor: cmd.Actor, importID: cmd.Request.ImportID, rows: cmd.Request.Rows,
		assume: cmd.Request.AssumeKeys, dryRun: cmd.Request.DryRun, fileName: cmd.Request.FileName,
		lastChunk: cmd.Request.LastChunk, retry: cmd.Retry, chunkID: cmd.ChunkID}
	var skipped []bulkimport.SkippedRow // the released rows left in the inbox
	if cmd.Retry != nil {
		held, err := readHeld[ImportCustomerAccountRow](ctx, h.held, cmd.TenantID, bulkimport.KindCustomerAccounts, cmd.Retry, cmd.Released)
		if err != nil {
			return bulkimport.LandingResult{}, err
		}
		if len(held.Rows) == 0 {
			return bulkimport.LandingResult{ImportID: held.ImportID, Skipped: held.Skipped}, nil // every released row was stale
		}
		c.importID, c.rows, c.refs, c.dryRun, skipped = held.ImportID, held.Rows, held.Refs, false, held.Skipped
	}
	if err := bulkimport.CheckStart(bulkimport.Start{Actor: cmd.Actor, ImportID: c.importID, DryRun: c.dryRun,
		Retry: cmd.Retry != nil, CommandID: cmd.CommandID}); err != nil {
		return bulkimport.LandingResult{}, err
	}
	if c.dryRun {
		return h.land(ctx, c)
	}
	var res bulkimport.LandingResult
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		var err error
		res, err = h.land(ctx, c)
		return err
	})
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	res.Skipped = skipped
	return res, nil
}

// land decides every row and, unless it is a dry run, writes the chunk.
func (h ImportCustomerAccountsHandler) land(ctx context.Context, c accountChunk) (bulkimport.LandingResult, error) {
	kind := bulkimport.KindCustomerAccounts
	keys := make([]string, len(c.rows))
	for i, r := range c.rows {
		keys[i] = r.Key
	}
	known, err := h.accounts.ListIDsBySourceKeys(ctx, c.tenant, keys)
	if err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("orders import: known keys: %w", err)
	}
	rows := bulkimport.Triage(kind, bulkimport.TriageImport(c.importID, c.retry != nil), c.rows, known, c.assume[kind])
	parsed := make(map[int]accountRow, len(rows))
	var undecided []string
	for i := range rows {
		if rows[i].State != "" {
			continue
		}
		a := readAccount(c.rows[i])
		rows[i].Notes = a.notes
		parsed[i] = a
		undecided = append(undecided, rows[i].SourceKey)
	}
	leads, err := h.link(ctx, c, rows, parsed, undecided)
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	if err := h.clash(ctx, c, rows, parsed, leads); err != nil {
		return bulkimport.LandingResult{}, err
	}
	for i := range parsed {
		rows[i].State = bulkimport.StateCreated
		if !c.dryRun {
			rows[i].ID = leads[i]
		}
	}
	holds, err := bulkimport.HoldToFix(c.rows, rows, nil)
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	if c.dryRun {
		return bulkimport.LandingResult{ImportID: c.importID, Rows: rows}, nil
	}
	if err := h.write(ctx, c, rows, parsed, leads, holds); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: c.importID, Rows: rows}, nil
}

// link resolves each undecided row's parent customer by its key: the customer's lead id. A customer
// that has not landed (or, on a dry run, is not assumed) leaves the row to fix, waiting for it; the row
// then leaves parsed. It answers row index → lead id.
func (h ImportCustomerAccountsHandler) link(ctx context.Context, c accountChunk, rows []bulkimport.Landed,
	parsed map[int]accountRow, keys []string,
) (map[int]string, error) {
	resolved := map[string]string{}
	if len(keys) > 0 {
		got, err := h.customers.CustomersByKey(ctx, c.tenant, keys)
		if err != nil {
			return nil, fmt.Errorf("orders import: customers by key: %w", err)
		}
		resolved = got
	}
	parents := bulkimport.Parents{Resolved: resolved, Assumed: map[string]bool{}}
	for _, k := range c.assume[bulkimport.KindCustomers] {
		parents.Assumed[k] = true
	}
	leads := make(map[int]string, len(parsed))
	for i := range parsed {
		id, reason := parents.Link(bulkimport.Ref{Kind: bulkimport.KindCustomers, SourceKey: rows[i].SourceKey})
		if reason != nil {
			rows[i].State, rows[i].Reasons = bulkimport.StateToFix, []bulkimport.Reason{*reason}
			delete(parsed, i)
			continue
		}
		leads[i] = id
	}
	return leads, nil
}

// clash leaves to fix every row whose customer already has an account, however it was set (by hand, or by
// an earlier import under another key): clashes_with, naming the customer's record. A customer a later row
// of the chunk names again clashes with the earlier row, which lands. The row leaves parsed; an import only
// creates accounts for customers that have none.
func (h ImportCustomerAccountsHandler) clash(ctx context.Context, c accountChunk, rows []bulkimport.Landed,
	parsed map[int]accountRow, leads map[int]string,
) error {
	ids := make([]string, 0, len(parsed))
	for i := range parsed {
		if leads[i] != "" { // a customer a dry run only assumes has no id, so no account to read
			ids = append(ids, leads[i])
		}
	}
	if len(ids) == 0 {
		return nil
	}
	has, err := h.accounts.ListLeadIDsWithAccount(ctx, c.tenant, ids)
	if err != nil {
		return fmt.Errorf("orders import: customers with an account: %w", err)
	}
	first := map[string]int{}
	for i := range rows {
		if _, ok := parsed[i]; !ok {
			continue
		}
		lead := leads[i]
		if lead == "" {
			continue
		}
		reason := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: fieldSourceKey}
		switch j, earlier := first[lead]; {
		case has[lead]:
			reason.RecordID = lead
		case earlier:
			reason.Ref = &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: rows[j].SourceKey}
		default:
			first[lead] = i
			continue
		}
		rows[i].State, rows[i].Reasons = bulkimport.StateToFix, []bulkimport.Reason{reason}
		delete(parsed, i)
	}
	return nil
}

// write lands the chunk inside the transaction on ctx: the accounts, then the chunk's one event.
func (h ImportCustomerAccountsHandler) write(ctx context.Context, c accountChunk, rows []bulkimport.Landed,
	parsed map[int]accountRow, leads map[int]string, holds []bulkimport.Held) error {
	at := h.now().UTC()
	by := membership.ID("")
	if c.actor.MembershipID != uuid.Nil {
		by = membership.ID(c.actor.MembershipID.String())
	}
	var (
		accounts []*customeraccount.Account
		leadIDs  = []uuid.UUID{}
	)
	for i := range rows {
		a, ok := parsed[i]
		if !ok {
			continue
		}
		origin, err := bulkimport.NewOrigin(c.importID, rows[i].SourceKey)
		if err != nil {
			return fmt.Errorf("orders import: origin of %s: %w", rows[i].SourceKey, err)
		}
		acct, err := customeraccount.NewImported(c.tenant, leads[i], a.termsDays, a.limitPaise, origin, by, c.actor.OperatorPersonID, at)
		if err != nil {
			return fmt.Errorf("orders import: account of %s: %w", rows[i].SourceKey, err)
		}
		accounts = append(accounts, acct)
		id, err := uuid.Parse(leads[i])
		if err != nil {
			return fmt.Errorf("orders import: customer id %q: %w", leads[i], err)
		}
		leadIDs = append(leadIDs, id)
	}
	if len(accounts) > 0 {
		if err := h.accounts.AddMany(ctx, c.tenant, accounts); err != nil {
			if errors.Is(err, customeraccount.ErrSourceKeyTaken) || errors.Is(err, customeraccount.ErrAccountExists) {
				err = fmt.Errorf("%w: %w", bulkimport.ErrConflict, err)
			}
			return fmt.Errorf("orders import: accounts: %w", err)
		}
	}
	tid, err := uuid.Parse(c.tenant.String())
	if err != nil {
		return fmt.Errorf("orders import: tenant id: %w", err)
	}
	chunkID := c.chunkID
	if chunkID == uuid.Nil {
		chunkID = h.newChunkID()
	}
	var retried []bulkimport.RetriedRow
	chunk := bulkimport.Chunk{Tenant: tenancy.ID(c.tenant.String()), Actor: c.actor, ImportID: c.importID, Kind: bulkimport.KindCustomerAccounts,
		FileName: c.fileName, LastChunk: c.lastChunk}
	if c.retry != nil {
		retried, chunk.Retry, chunk.CascadeKinds = bulkimport.RetriedRows(c.refs, rows), true, c.retry.CascadeKinds
	}
	evt := integrationevents.CustomerAccountsImportedV1{ChunkFacts: bulkimport.ChunkFactsOf(chunk, rows, holds, retried, chunkID, at),
		TenantIDClaim: tid, LeadIDs: leadIDs}
	if err := h.events.EnqueueInTx(ctx, evt); err != nil {
		return fmt.Errorf("orders import: event: %w", err)
	}
	return nil
}
