package command

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// ImportOpeningPayableRowsCommand is one chunk of an opening_payables import into TenantID by Actor (exactly
// one of a member and an operator person). CommandID is the request's X-Command-Id: a commit requires one.
// Retry marks a retry of rows the Import inbox holds (design §4.2.3): the rows are read through the
// [HeldRowReader] and land under the import that held them, so Request carries none; ChunkID names the
// chunk (zero: a fresh one; the released-rows subscriber derives one, so a redelivery is the same chunk).
type ImportOpeningPayableRowsCommand struct {
	TenantID  tenancy.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportOpeningPayableRow]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	// Released is the released-rows subscriber's: see [bulkimport.ChunkIn]; the rows it skipped are on the result.
	Released bool
	ChunkID  uuid.UUID
}

// ImportOpeningPayablesHandler lands a chunk of a supplier's open bills row by row (ADR 0081, design
// 2026-12-12 §4.3): what the company owed a supplier at the cut-over. Every row ends created, already
// there (its key is on an entry), or to fix. bulkimport.Triage applies rules 1 to 3 (the record is its own
// claim); this handler the row rules ([readPayableRow]), rule 5 (the supplier is linked through the
// suppliers' own keys: a supplier not landed yet, or still to fix in the inbox, makes the row wait for it)
// and the natural-key rule (a bill is its supplier, number and date; a supplier has one difference).
// A due date the row leaves out is the bill date plus the supplier's payment terms.
//
// A dry run reads only. A commit is one tenant transaction: the entries in one statement (with their
// Registered event), then ONE OpeningPayablesImportedV1 that carries the chunk's claims and its to-fix
// rows for the Import inbox, which the imports module projects. A retry reads its held rows, lands them
// the same way under their import, and its event names them (Retried).
type ImportOpeningPayablesHandler struct {
	money      MoneyLocker
	uow        pg.TenantUnitOfWork
	payables   openingpayable.Repository
	bills      bill.Repository
	suppliers  supplier.Repository
	held       HeldRowReader
	events     ImportEventEnqueuer
	now        func() time.Time
	newID      func() openingpayable.ID
	newChunkID func() uuid.UUID
}

// NewImportOpeningPayablesHandler wires the handler; every dependency is required.
func NewImportOpeningPayablesHandler(uow pg.TenantUnitOfWork, money MoneyLocker, payables openingpayable.Repository, bills bill.Repository, suppliers supplier.Repository, held HeldRowReader,
	events ImportEventEnqueuer, now func() time.Time, newID func() openingpayable.ID, newChunkID func() uuid.UUID,
) ImportOpeningPayablesHandler {
	if uow == nil || money == nil || payables == nil || bills == nil || suppliers == nil || held == nil || events == nil || now == nil || newID == nil || newChunkID == nil {
		panic("command: NewImportOpeningPayablesHandler all dependencies required")
	}
	return ImportOpeningPayablesHandler{uow: uow, money: money, payables: payables, bills: bills, suppliers: suppliers, held: held, events: events,
		now: now, newID: newID, newChunkID: newChunkID}
}

// Handle lands the chunk and answers every row's outcome, in row order ([bulkimport.RunChunk]).
func (h ImportOpeningPayablesHandler) Handle(ctx context.Context, cmd ImportOpeningPayableRowsCommand) (bulkimport.LandingResult, error) {
	return bulkimport.RunChunk(ctx, bulkimport.ChunkSteps[ImportOpeningPayableRow]{Kind: bulkimport.KindOpeningPayables, InTenantTx: h.uow.WithinTenantTx, Read: readHeld(h.held), Conflict: keyTaken,
		Dry: func(ctx context.Context, req bulkimport.LandingRequest[ImportOpeningPayableRow]) ([]bulkimport.Landed, error) {
			out, _, _, err := h.decide(ctx, cmd, req, false, h.now())
			return out, err
		},
		Land: func(ctx context.Context, req bulkimport.LandingRequest[ImportOpeningPayableRow], retry *bulkimport.RetryOf) ([]bulkimport.Landed, error) {
			return h.land(ctx, cmd, req, retry, h.now())
		}},
		bulkimport.ChunkIn[ImportOpeningPayableRow]{TenantID: tenancy.ID(cmd.TenantID), Actor: cmd.Actor, Request: cmd.Request, CommandID: cmd.CommandID, Retry: cmd.Retry,
			Released: cmd.Released})
}

// land writes what decide judged, in the transaction on ctx: the entries (their Registered event drains
// with them) and the chunk's event, which carries the claims, the to-fix rows to hold and, on a retry, how
// each retried row landed.
func (h ImportOpeningPayablesHandler) land(ctx context.Context, cmd ImportOpeningPayableRowsCommand, req bulkimport.LandingRequest[ImportOpeningPayableRow], retry *bulkimport.RetryOf, now time.Time) ([]bulkimport.Landed, error) {
	out, made, holds, err := h.decide(ctx, cmd, req, retry != nil, now)
	if err != nil {
		return nil, err
	}
	if len(made) > 0 {
		if err := h.payables.AddMany(ctx, cmd.TenantID, made); err != nil {
			return nil, fmt.Errorf("import opening payables: %w", err)
		}
	}
	chunk := bulkimport.Chunk{Tenant: tenancy.ID(cmd.TenantID.String()), Actor: cmd.Actor, ImportID: req.ImportID,
		Kind: bulkimport.KindOpeningPayables, FileName: req.FileName, LastChunk: req.LastChunk, Retry: retry != nil}
	var retried []bulkimport.RetriedRow
	if retry != nil {
		chunk.CascadeKinds = retry.CascadeKinds
		retried = bulkimport.RetriedRows(retry.Rows, out)
	}
	chunkID := cmd.ChunkID
	if chunkID == uuid.Nil {
		chunkID = h.newChunkID()
	}
	ids := make([]string, len(made))
	for i, p := range made {
		ids[i] = p.ID().String()
	}
	tid, payableIDs, err := chunkIDs(cmd.TenantID, "opening payable id", ids)
	if err != nil {
		return nil, fmt.Errorf("import opening payables: %w", err)
	}
	ev := integrationevents.OpeningPayablesImportedV1{ChunkFacts: bulkimport.ChunkFactsOf(chunk, out, holds, retried, chunkID, now),
		TenantIDClaim: tid, PayableIDs: payableIDs}
	if err := h.events.EnqueueInTx(ctx, ev); err != nil {
		return nil, fmt.Errorf("import opening payables: enqueue: %w", err)
	}
	return out, nil
}

// payableDraft is a row that passed Triage and the row rules, and the supplier it is linked to ("" while a
// dry run only assumes the supplier).
type payableDraft struct {
	payableRow
	supplierID string
}

// decide judges every row of the chunk and builds the entries of the rows that land, in row order, and the
// to-fix rows as the inbox would hold them (none on a retry: they are held already). It reads only.
func (h ImportOpeningPayablesHandler) decide(ctx context.Context, cmd ImportOpeningPayableRowsCommand, req bulkimport.LandingRequest[ImportOpeningPayableRow], retry bool, now time.Time) ([]bulkimport.Landed, []*openingpayable.OpeningPayable, []bulkimport.Held, error) {
	rows := req.Rows
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	// The record says the key is there, and which import landed it: Triage tells a repeat inside this import
	// (duplicate_in_workbook) from a key an earlier import landed (already_there).
	known, err := h.known(ctx, cmd.TenantID, keys)
	if err != nil {
		return nil, nil, nil, err
	}
	out := bulkimport.Triage(bulkimport.KindOpeningPayables, bulkimport.TriageImport(req.ImportID, retry), rows, known, req.AssumeKeys[bulkimport.KindOpeningPayables])
	// The business day is the market's (its UTC offset is MARKET data, not a company setting: the policy's
	// default is every company's), as the bills route reads it.
	today := company.BusinessDay(now)
	drafts, err := h.link(ctx, cmd.TenantID, req, out, today)
	if err != nil {
		return nil, nil, nil, err
	}
	if !req.DryRun { // a dry run writes nothing, so it waits for no one
		if err := h.lockSuppliers(ctx, cmd.TenantID, drafts); err != nil {
			return nil, nil, nil, err
		}
	}
	posted, billed, terms, err := h.readPosted(ctx, cmd.TenantID, drafts)
	if err != nil {
		return nil, nil, nil, err
	}
	var made []*openingpayable.OpeningPayable
	first := map[payableKey]int{}
	taken, err := bulkimport.NewTaken(req.DryRun && !retry, req.AssumeTaken).Confirm(ctx, req.ImportID,
		func(ctx context.Context, keys []string) (map[string]bulkimport.Known, error) {
			return h.known(ctx, cmd.TenantID, keys)
		})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import opening payables: %w", err)
	}
	for i := range rows {
		d, ok := drafts[i]
		if !ok {
			continue
		}
		if len(d.reasons) == 0 && d.unique() {
			d.reasons = clashes(d, i, first, posted, billed, taken, out, rows)
		}
		out[i].Notes = d.notes
		if len(d.reasons) > 0 {
			out[i].State, out[i].Reasons = bulkimport.StateToFix, d.reasons
			continue
		}
		out[i].State = bulkimport.StateCreated
		if gaps := openingpayable.MissingFieldsOf(d.kind, d.number); len(gaps) > 0 {
			out[i].State, out[i].MissingFields = bulkimport.StateIncomplete, gaps // a bill without its number
		}
		if d.unique() {
			out[i].Takes = []string{d.key().taken(d.clashField())}
		}
		if d.supplierID == "" { // a dry run assumes the supplier: nothing to post
			continue
		}
		p, err := h.entry(cmd, req.ImportID, rows[i].Key, d, terms[d.supplierID], now)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("import opening payables: row %d: %w", i, err)
		}
		made = append(made, p)
		out[i].ID = p.ID().String()
	}
	if retry {
		return out, made, nil, nil
	}
	holds, err := bulkimport.HoldToFix(rows, out, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	return out, made, holds, nil
}

// link reads the rows Triage left undecided (the row rules) and links each to its supplier by the
// suppliers' own source keys: a key no supplier carries makes the row wait for it (waiting_for), unless a
// dry run assumes it landed. The drafts are by row index; a row with a reason is still a draft.
func (h ImportOpeningPayablesHandler) link(ctx context.Context, tid tenancy.ID, req bulkimport.LandingRequest[ImportOpeningPayableRow], out []bulkimport.Landed, today time.Time) (map[int]*payableDraft, error) {
	drafts := make(map[int]*payableDraft, len(out))
	var partyKeys []string
	for i := range out {
		if out[i].State != "" {
			continue
		}
		d := &payableDraft{payableRow: readPayableRow(req.Rows[i], today)}
		drafts[i] = d
		if d.partyKey != "" && bulkimport.SourceKeyCode(d.partyKey) == "" {
			partyKeys = append(partyKeys, d.partyKey)
		}
	}
	parents := bulkimport.Parents{Resolved: map[string]string{}, Assumed: map[string]bool{}}
	if len(partyKeys) > 0 {
		got, err := h.suppliers.ListIDsBySourceKeys(ctx, tid, bulkimport.StorableKeys(partyKeys))
		if err != nil {
			return nil, fmt.Errorf("import opening payables: suppliers: %w", err)
		}
		for k, id := range got {
			parents.Resolved[k] = id.ID.String()
		}
	}
	for _, k := range req.AssumeKeys[bulkimport.KindSuppliers] {
		parents.Assumed[k] = true
	}
	for _, d := range drafts {
		if d.partyKey == "" {
			continue
		}
		id, reason := parents.Link(bulkimport.Ref{Kind: bulkimport.KindSuppliers, SourceKey: d.partyKey})
		if reason != nil {
			reason.Field = payableFieldPartyKey
			d.reasons = append(d.reasons, *reason)
		}
		d.supplierID = id
	}
	return drafts, nil
}

// lockSuppliers takes the money lock of every supplier the chunk names, in id order, before their invoices are
// read: a bill entered or revised meanwhile is then seen, and none is entered until the chunk is written.
func (h ImportOpeningPayablesHandler) lockSuppliers(ctx context.Context, tid tenancy.ID, drafts map[int]*payableDraft) error {
	var ids []string
	for _, d := range drafts {
		if d.supplierID != "" {
			ids = append(ids, d.supplierID)
		}
	}
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		if err := h.money.LockMoney(ctx, tid, id); err != nil {
			return fmt.Errorf("import opening payables: lock the supplier's money: %w", err)
		}
	}
	return nil
}

// readPosted reads what the rows that can land depend on: the entries already holding their natural keys
// (posted, by key), the invoices a bill has already entered (billed) and the payment terms of their suppliers (the days a missing due date is worked out from;
// bill.TermsDays: capped for a micro or small supplier, as a posted bill's due date is).
func (h ImportOpeningPayablesHandler) readPosted(ctx context.Context, tid tenancy.ID, drafts map[int]*payableDraft) (map[openingpayable.Key]openingpayable.ID, map[bill.Invoice]bool, map[string]int, error) {
	var keys []openingpayable.Key
	var suppliers []supplier.ID
	var invoiceKeys, invoiceParties []string
	seen := map[string]bool{}
	for _, d := range drafts {
		if len(d.reasons) > 0 || d.supplierID == "" {
			continue
		}
		if d.unique() {
			keys = append(keys, openingpayable.KeyOf(d.supplierID, d.kind, d.number, d.billDate))
			if d.kind == openingpayable.KindBill {
				invoiceKeys = append(invoiceKeys, bill.InvoiceKey(d.number))
				invoiceParties = append(invoiceParties, d.supplierID)
			}
		}
		if !seen[d.supplierID] {
			seen[d.supplierID] = true
			suppliers = append(suppliers, supplier.ID(d.supplierID))
		}
	}
	posted, err := h.payables.ListIDsByKey(ctx, tid, keys)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import opening payables: posted entries: %w", err)
	}
	invoices, err := h.bills.ListInvoices(ctx, tid, invoiceParties, invoiceKeys)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import opening payables: billed invoices: %w", err)
	}
	billed := make(map[bill.Invoice]bool, len(invoices))
	for _, in := range invoices {
		billed[in] = true
	}
	got, err := h.suppliers.ListPaymentTermsByIDs(ctx, tid, suppliers)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import opening payables: supplier terms: %w", err)
	}
	terms := make(map[string]int, len(got))
	for id, t := range got {
		terms[id.String()] = bill.TermsDays(t.Days, t.MSME.DueDateCapped())
	}
	return posted, billed, terms, nil
}

// known is the entries that carry keys, and the import that landed each: rule 3's lookup, and a commit's
// check of the rows assume_taken names ([bulkimport.Taken.Confirm]).
func (h ImportOpeningPayablesHandler) known(ctx context.Context, tid tenancy.ID, keys []string) (map[string]bulkimport.Known, error) {
	there, err := h.payables.ListIDsBySourceKeys(ctx, tid, bulkimport.StorableKeys(keys))
	if err != nil {
		return nil, fmt.Errorf("import opening payables: known keys: %w", err)
	}
	known := make(map[string]bulkimport.Known, len(there))
	for k, r := range there {
		known[k] = bulkimport.Known{RecordID: r.ID.String(), ImportID: r.ImportID}
	}
	return known, nil
}

// clashes is the natural-key rule for row i (final review I1): an entry already posted holds the key
// (clashes_with naming that record, and the row of an earlier chunk of the import that took the key), an
// earlier chunk of the import took it (a dry run: naming that row; [bulkimport.Taken.First]), or an earlier
// row of the chunk that lands takes it (clashes_with naming that row, and the record it posted). A row that
// does not clash takes its key. An invoice a purchase bill holds (billed) clashes too.
func clashes(d *payableDraft, i int, first map[payableKey]int, posted map[openingpayable.Key]openingpayable.ID, billed map[bill.Invoice]bool, taken bulkimport.Taken, out []bulkimport.Landed, rows []ImportOpeningPayableRow) []bulkimport.Reason {
	reason := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: d.clashField()}
	if d.kind == openingpayable.KindBill && billed[bill.Invoice{SupplierID: d.supplierID, Key: bill.InvoiceKey(d.number), FiscalYear: bill.FiscalYear(d.billDate)}] {
		return []bulkimport.Reason{reason} // a purchase bill holds the invoice: no opening record to name
	}
	id, held := openingpayable.ID(""), false
	if d.supplierID != "" {
		id, held = posted[openingpayable.KeyOf(d.supplierID, d.kind, d.number, d.billDate)]
	}
	if reason.Ref = taken.First(bulkimport.KindOpeningPayables, d.key().taken(d.clashField()), id.String()); held || reason.Ref != nil {
		if held {
			reason.RecordID = id.String()
		}
		return []bulkimport.Reason{reason}
	}
	if j, earlier := first[d.key()]; earlier {
		reason.Ref = &bulkimport.Ref{Kind: bulkimport.KindOpeningPayables, SourceKey: rows[j].Key}
		reason.RecordID = out[j].ID
		return []bulkimport.Reason{reason}
	}
	first[d.key()] = i
	return nil
}

// entry builds the opening payable a landing row posts, carrying its origin (the import and the row's
// key). A missing due date is the bill date plus termsDays.
func (h ImportOpeningPayablesHandler) entry(cmd ImportOpeningPayableRowsCommand, importID uuid.UUID, key string, d *payableDraft, termsDays int, now time.Time) (*openingpayable.OpeningPayable, error) {
	origin, err := bulkimport.NewOrigin(importID, key)
	if err != nil {
		return nil, err
	}
	operator := ""
	if cmd.Actor.OperatorPersonID != uuid.Nil {
		operator = cmd.Actor.OperatorPersonID.String()
	}
	if d.kind == openingpayable.KindOnAccount {
		termsDays = 0 // an on-account payment is never due
	}
	return openingpayable.NewImported(openingpayable.NewInput{ID: h.newID(), TenantID: cmd.TenantID, SupplierID: d.supplierID,
		Kind: d.kind, Number: d.number, BillDate: d.billDate, DueOn: d.dueOn, TermsDays: termsDays, BillAmountPaise: d.billAmountPaise,
		OpenPaise: d.openPaise, Actor: membershipOf(cmd.Actor), OperatorPersonID: operator, Now: now.UTC()}, origin)
}
