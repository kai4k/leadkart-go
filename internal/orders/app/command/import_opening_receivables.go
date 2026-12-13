package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// ImportOpeningReceivablesCommand is one chunk of an opening_receivables import into TenantID; the port
// builds Actor (a member, or the operator of an impersonation session). Retry marks the retry of rows
// the Import inbox holds (the retry route, or the released-rows subscriber): the rows are then the held
// rows' payloads and the import is the one that held them, so Request carries neither.
type ImportOpeningReceivablesCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportOpeningReceivableRow]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	// ChunkID names the chunk of a retry the released-rows subscriber runs, derived from the release
	// event so a redelivery is the same chunk to the import log; zero mints one.
	ChunkID uuid.UUID
	// Released marks a retry the cascade runs: a row gone, closed, edited since or not the kind's row is
	// left in the inbox for its person and the others land.
	Released bool
}

// ImportOpeningReceivablesHandler lands an opening_receivables chunk row by row (ADR 0081, design
// 2026-12-12 §4.3): a customer's open bill or opening difference becomes an Orders opening receivable,
// carrying the row's own source key. The customer is named by the key its customer_accounts row landed
// under; one not landed yet leaves the row to fix, waiting for it, and the inbox's cascade lands it on
// retry. The chunk's one event feeds the import log and the Import inbox.
type ImportOpeningReceivablesHandler struct {
	uow         pg.TenantUnitOfWork
	receivables openingreceivable.Repository
	accounts    customeraccount.Repository
	rules       CreditRulesReader
	held        HeldRowReader
	events      OutboxEnqueuer
	now         func() time.Time
	newID       func() string
	newChunkID  func() uuid.UUID
}

// NewImportOpeningReceivablesHandler wires the handler; every dependency is required.
func NewImportOpeningReceivablesHandler(uow pg.TenantUnitOfWork, receivables openingreceivable.Repository, accounts customeraccount.Repository,
	rules CreditRulesReader, held HeldRowReader, events OutboxEnqueuer, now func() time.Time, newID func() string, newChunkID func() uuid.UUID,
) ImportOpeningReceivablesHandler {
	if uow == nil || receivables == nil || accounts == nil || rules == nil || held == nil || events == nil ||
		now == nil || newID == nil || newChunkID == nil {
		panic("command: NewImportOpeningReceivablesHandler requires every dependency")
	}
	return ImportOpeningReceivablesHandler{uow: uow, receivables: receivables, accounts: accounts, rules: rules, held: held,
		events: events, now: now, newID: newID, newChunkID: newChunkID}
}

// receivableChunk is a chunk as the handler lands it, a retry's rows read from the inbox included.
type receivableChunk struct {
	tenant    tenant.ID
	actor     bulkimport.Actor
	importID  uuid.UUID
	rows      []ImportOpeningReceivableRow
	assume    map[bulkimport.Kind][]string
	dryRun    bool
	fileName  string
	lastChunk bool
	retry     *bulkimport.RetryOf
	refs      []bulkimport.RowRef
	chunkID   uuid.UUID
	// taken is what the earlier chunks of the import took (assume_taken; none on a retry).
	taken bulkimport.Taken
}

// Handle runs a dry run (reads only: every row's state), a commit (one tenant transaction: triage, the
// row rules, the customers' accounts, the receivables, one event) or a retry of held rows (the same,
// under the import that held them). A commit without a command id is [bulkimport.ErrCommandIDRequired]; a
// key or natural key another commit posted meanwhile is [bulkimport.ErrConflict]. A retry of a row that
// is missing, of another kind, closed or edited since is refused ([bulkimport.ErrHeldRowNotFound] and its kin).
func (h ImportOpeningReceivablesHandler) Handle(ctx context.Context, cmd ImportOpeningReceivablesCommand) (bulkimport.LandingResult, error) {
	c := receivableChunk{tenant: cmd.TenantID, actor: cmd.Actor, importID: cmd.Request.ImportID, rows: cmd.Request.Rows,
		assume: cmd.Request.AssumeKeys, dryRun: cmd.Request.DryRun, fileName: cmd.Request.FileName,
		lastChunk: cmd.Request.LastChunk, retry: cmd.Retry, chunkID: cmd.ChunkID,
		taken: bulkimport.NewTaken(cmd.Request.DryRun && cmd.Retry == nil, cmd.Request.AssumeTaken)}
	var skipped []bulkimport.SkippedRow // the released rows left in the inbox
	if cmd.Retry != nil {
		held, err := readHeld[ImportOpeningReceivableRow](ctx, h.held, cmd.TenantID, bulkimport.KindOpeningReceivables, cmd.Retry, cmd.Released)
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
func (h ImportOpeningReceivablesHandler) land(ctx context.Context, c receivableChunk) (bulkimport.LandingResult, error) {
	kind := bulkimport.KindOpeningReceivables
	keys := make([]string, len(c.rows))
	for i, r := range c.rows {
		keys[i] = r.Key
	}
	known, err := h.receivables.ListIDsBySourceKeys(ctx, c.tenant, keys)
	if err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("opening receivables import: known keys: %w", err)
	}
	// A commit names an earlier chunk's row only beside the entry this import posted under its key.
	if c.taken, err = c.taken.Confirm(ctx, c.importID, func(ctx context.Context, keys []string) (map[string]bulkimport.Known, error) {
		return h.receivables.ListIDsBySourceKeys(ctx, c.tenant, keys)
	}); err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("opening receivables import: %w", err)
	}
	rules, err := h.rules.CreditRules(ctx, c.tenant)
	if err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("opening receivables import: credit rules: %w", err)
	}
	today := expiry.BusinessDay(h.now(), rules.OffsetMinutes)
	rows := bulkimport.Triage(kind, bulkimport.TriageImport(c.importID, c.retry != nil), c.rows, known, c.assume[kind])
	bills := make(map[int]billRow, len(rows))
	for i := range rows {
		if rows[i].State == "" {
			bills[i] = normaliseBill(c.rows[i], today)
		}
	}
	if err := h.link(ctx, c, bills); err != nil {
		return bulkimport.LandingResult{}, err
	}
	clashes, err := h.clashes(ctx, c, bills)
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	for i, b := range bills {
		rows[i].Notes = b.notes
		if len(b.reasons) > 0 {
			rows[i].State, rows[i].Reasons = bulkimport.StateToFix, b.reasons
			delete(bills, i)
			continue
		}
		rows[i].State = bulkimport.StateCreated
		if gaps := openingreceivable.MissingFieldsOf(b.kind, b.number); len(gaps) > 0 {
			rows[i].State, rows[i].MissingFields = bulkimport.StateIncomplete, gaps // a bill without its number
		}
		if b.unique() {
			rows[i].Takes = []string{b.taken()}
		}
	}
	if c.dryRun {
		if _, err := bulkimport.HoldToFix(c.rows, rows, nil); err != nil { // the notes a commit's holds add
			return bulkimport.LandingResult{}, err
		}
		return bulkimport.LandingResult{ImportID: c.importID, Rows: rows}, nil
	}
	if err := h.write(ctx, c, rules, rows, bills, clashes); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: c.importID, Rows: rows}, nil
}

// link gives each row that passed the row rules its customer's lead: the account its party_key names,
// landed by a customer_accounts row, or on a dry run assumed from an earlier sheet. A customer account
// that has not landed leaves the row to fix, waiting for it.
func (h ImportOpeningReceivablesHandler) link(ctx context.Context, c receivableChunk, bills map[int]billRow) error {
	var keys []string
	for _, b := range bills {
		if b.partyKey != "" && bulkimport.SourceKeyCode(b.partyKey) == "" {
			keys = append(keys, b.partyKey)
		}
	}
	parents := bulkimport.Parents{Resolved: map[string]string{}, Assumed: map[string]bool{}}
	if len(keys) > 0 {
		known, err := h.accounts.ListIDsBySourceKeys(ctx, c.tenant, keys)
		if err != nil {
			return fmt.Errorf("opening receivables import: known customer accounts: %w", err)
		}
		for k, v := range known {
			parents.Resolved[k] = v.RecordID
		}
	}
	for _, k := range c.assume[bulkimport.KindCustomerAccounts] {
		parents.Assumed[k] = true
	}
	for i, b := range bills {
		if b.partyKey != "" {
			id, reason := parents.Link(bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: b.partyKey})
			if reason != nil {
				reason.Field = fieldPartyKey
				b.reasons = append(b.reasons, *reason)
			}
			b.partyID = id
		}
		bills[i] = b
	}
	return nil
}

// naturalKey is a bill's natural key as the chunk compares its rows (final review I1): the customer (by
// its source key, which a dry run may only assume), the entry, and for a bill or an on-account receipt
// its number and date.
type naturalKey struct {
	partyKey, number string
	kind             openingreceivable.Kind
	billDate         time.Time
}

// natural is b's natural key in the chunk.
func (b billRow) natural() naturalKey {
	k := naturalKey{partyKey: b.partyKey, kind: b.kind}
	if b.kind != openingreceivable.KindDifference {
		k.number, k.billDate = b.number, b.billDate
	}
	return k
}

// clashField is the row member a clash of b names: a bill's (or an on-account receipt's) number, a
// difference's entry.
func (b billRow) clashField() string {
	if b.kind == openingreceivable.KindDifference {
		return fieldEntry
	}
	return fieldBillNumber
}

// clashes marks to fix every bill whose natural key (a bill or a numbered on-account receipt: its customer,
// number and date; a difference: its customer; an unnumbered on-account receipt has none) an opening already posted holds, under another source key (clashes_with
// naming the record, and the row of an earlier chunk of the import that took it, c.taken), an earlier chunk
// of the import took (a dry run: naming that row), or an earlier row of the chunk takes (clashes_with naming that row; the commit
// adds its record). It answers the in-chunk clashes, row to the earlier row. A customer a dry run only
// assumes has no record to read against.
func (h ImportOpeningReceivablesHandler) clashes(ctx context.Context, c receivableChunk, bills map[int]billRow) (map[int]int, error) {
	var keys []openingreceivable.Key
	for _, b := range bills {
		if len(b.reasons) == 0 && b.partyID != "" && b.unique() {
			keys = append(keys, openingreceivable.KeyOf(b.partyID, b.kind, b.number, b.billDate))
		}
	}
	posted, err := h.receivables.ListIDsByKey(ctx, c.tenant, keys)
	if err != nil {
		return nil, fmt.Errorf("opening receivables import: posted receivables: %w", err)
	}
	first := map[naturalKey]int{}
	inChunk := map[int]int{}
	for i := range c.rows {
		b, ok := bills[i]
		if !ok || len(b.reasons) > 0 || !b.unique() {
			continue
		}
		recordID := ""
		if b.partyID != "" {
			recordID = posted[openingreceivable.KeyOf(b.partyID, b.kind, b.number, b.billDate)].String()
		}
		reason := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: b.clashField(),
			Ref: c.taken.First(bulkimport.KindOpeningReceivables, b.taken(), recordID)}
		switch j, earlier := first[b.natural()]; {
		case recordID != "":
			reason.RecordID = recordID
		case reason.Ref != nil: // an earlier chunk of the import took it (a dry run: nothing posted)
		case earlier:
			reason.Ref = &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: c.rows[j].Key}
			inChunk[i] = j
		default:
			first[b.natural()] = i
			continue
		}
		b.reasons = append(b.reasons, reason)
		bills[i] = b
	}
	return inChunk, nil
}

// write lands the chunk inside the transaction on ctx: the receivables (each carrying its row's origin),
// each in-chunk clash naming the record its earlier row posted, then the chunk's one event.
func (h ImportOpeningReceivablesHandler) write(ctx context.Context, c receivableChunk, rules CreditRules, rows []bulkimport.Landed,
	bills map[int]billRow, clashes map[int]int) error {
	at := h.now().UTC()
	terms, err := h.terms(ctx, c.tenant, rules, bills)
	if err != nil {
		return err
	}
	by, operator := membership.ID(""), ""
	if c.actor.MembershipID != uuid.Nil {
		by = membership.ID(c.actor.MembershipID.String())
	}
	if c.actor.OperatorPersonID != uuid.Nil {
		operator = c.actor.OperatorPersonID.String()
	}
	var (
		receivables   []*openingreceivable.OpeningReceivable
		receivableIDs = []uuid.UUID{}
	)
	for i := range rows {
		b, ok := bills[i]
		if !ok {
			continue
		}
		rows[i].ID = h.newID()
		id, err := uuid.Parse(rows[i].ID)
		if err != nil {
			return fmt.Errorf("opening receivables import: minted id %q: %w", rows[i].ID, err)
		}
		origin, err := bulkimport.NewOrigin(c.importID, rows[i].SourceKey)
		if err != nil {
			return fmt.Errorf("opening receivables import: origin of %s: %w", rows[i].SourceKey, err)
		}
		r, err := openingreceivable.NewImported(openingreceivable.NewInput{
			ID: openingreceivable.ID(rows[i].ID), TenantID: c.tenant, CustomerLeadID: b.partyID, Kind: b.kind, Number: b.number,
			BillDate: b.billDate, DueOn: b.dueOn, TermsDays: b.terms(terms), BillAmountPaise: b.billAmountPaise,
			OpenPaise: b.openPaise, Actor: by, OperatorPersonID: operator, Now: at,
		}, origin)
		if err != nil {
			return fmt.Errorf("opening receivables import: receivable of %s: %w", rows[i].SourceKey, err)
		}
		receivables = append(receivables, r)
		receivableIDs = append(receivableIDs, id)
	}
	if len(receivables) > 0 {
		err := h.receivables.AddMany(ctx, c.tenant, receivables)
		if errors.Is(err, openingreceivable.ErrDuplicate) || errors.Is(err, openingreceivable.ErrSourceKeyTaken) {
			err = fmt.Errorf("%w: %w", bulkimport.ErrConflict, err)
		}
		if err != nil {
			return fmt.Errorf("opening receivables import: receivables: %w", err)
		}
	}
	nameClashRecords(rows, clashes)
	holds, err := bulkimport.HoldToFix(c.rows, rows, nil)
	if err != nil {
		return err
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
	chunk := bulkimport.Chunk{Tenant: tenancy.ID(c.tenant.String()), Actor: c.actor, ImportID: c.importID, Kind: bulkimport.KindOpeningReceivables,
		FileName: c.fileName, LastChunk: c.lastChunk}
	if c.retry != nil {
		retried, chunk.Retry, chunk.CascadeKinds = bulkimport.RetriedRows(c.refs, rows), true, c.retry.CascadeKinds
	}
	evt := integrationevents.OpeningReceivablesImportedV1{ChunkFacts: bulkimport.ChunkFactsOf(chunk, rows, holds, retried, chunkID, at),
		TenantIDClaim: tid, ReceivableIDs: receivableIDs}
	if err := h.events.EnqueueInTx(ctx, evt); err != nil {
		return fmt.Errorf("opening receivables import: event: %w", err)
	}
	return nil
}

// nameClashRecords gives each in-chunk clash (row to the earlier row) the record its earlier row posted.
func nameClashRecords(rows []bulkimport.Landed, clashes map[int]int) {
	for i, j := range clashes {
		for k, r := range rows[i].Reasons {
			if r.Code == bulkimport.CodeClashesWith && r.Ref != nil {
				rows[i].Reasons[k].RecordID = rows[j].ID
			}
		}
	}
}

// terms reads what a missing due date is worked out from: a customer's account terms, else the company
// default (credit.default_terms_days), as the function answers per lead. rules are the company's, read
// once per chunk.
func (h ImportOpeningReceivablesHandler) terms(ctx context.Context, tid tenant.ID, rules CreditRules, bills map[int]billRow,
) (func(leadID string) int, error) {
	leads := make([]string, 0, len(bills))
	for _, b := range bills {
		leads = append(leads, b.partyID)
	}
	if len(leads) == 0 {
		return func(string) int { return 0 }, nil
	}
	own, err := h.accounts.ListTermsDays(ctx, tid, leads)
	if err != nil {
		return nil, fmt.Errorf("opening receivables import: account terms: %w", err)
	}
	return func(lead string) int {
		var terms *int
		if d, ok := own[lead]; ok {
			terms = &d
		}
		return customeraccount.TermsOr(terms, rules.DefaultTermsDays)
	}, nil
}

// taken is the value a row that lands takes (rule 4): the field its clash names and its natural key, the
// customer by its source key.
func (b billRow) taken() string {
	k := b.natural()
	if k.kind == openingreceivable.KindDifference {
		return bulkimport.TakenValue(b.clashField(), k.partyKey, string(k.kind))
	}
	return bulkimport.TakenValue(b.clashField(), k.partyKey, string(k.kind), k.number, k.billDate.Format(time.DateOnly))
}

// unique reports whether the row's entry has a natural key: a bill or an on-account receipt without a
// number has none, so only its source key protects it (it takes no value and clashes with nothing).
func (b billRow) unique() bool {
	return openingreceivable.KeyOf(b.partyID, b.kind, b.number, b.billDate).Unique()
}

// terms are the credit terms the entry is posted with: its customer's (of), none for an on-account
// receipt, which is never due.
func (b billRow) terms(of func(leadID string) int) int {
	if b.kind == openingreceivable.KindOnAccount {
		return 0
	}
	return of(b.partyID)
}
