package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// SupplierBill is one opening bill of a supplier as Purchase posts it (an opening payable), in plain
// fields: Kind is "bill" or "difference"; a zero DueOn is BillDate plus TermsDays.
type SupplierBill struct {
	SupplierID, Kind, Number string
	BillDate, DueOn          time.Time
	TermsDays                int
	BillAmountPaise          *int64
	OpenPaise                int64
}

// SupplierBillKey is a supplier bill's natural key in plain fields (final review I1): a bill (Kind
// "bill") is its supplier, Number and BillDate; a supplier has one difference (Kind "difference",
// Number and BillDate zero).
type SupplierBillKey struct {
	SupplierID, Kind, Number string
	BillDate                 time.Time
}

// OpeningPayables is Purchase as an opening_bills import sees it, bound in cmd/internal/bridges. Every
// method joins the transaction on ctx (the chunk's); Land refuses to run without one
// (pg.ErrNoActiveTx), so a chunk's receivables and payables commit or roll back together.
type OpeningPayables interface {
	// Land posts the bills as opening payables carrying importID, authored by actor, and answers their
	// ids in the bills' order. A natural key another commit posted meanwhile is [bulkimport.ErrConflict].
	Land(ctx context.Context, tenantID tenant.ID, actor bulkimport.Actor, importID string, bills []SupplierBill) ([]string, error)
	// SupplierTerms answers the payment terms each of supplierIDs is billed on (the days a bill's due
	// date is worked out from).
	SupplierTerms(ctx context.Context, tenantID tenant.ID, supplierIDs []string) (map[string]int, error)
	// IDsByKey answers the opening payables already holding one of keys, by key (payable id).
	IDsByKey(ctx context.Context, tenantID tenant.ID, keys []SupplierBillKey) (map[SupplierBillKey]string, error)
}

// ImportOpeningBillsCommand is one chunk of an opening_bills import into TenantID; the port builds
// Actor (a member, or the operator of an impersonation session). Retry marks a row the Import inbox
// retries: it joins the caller's transaction, holds nothing and spends no budget.
type ImportOpeningBillsCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportOpeningBillRow]
	CommandID uuid.UUID
	Retry     bool
}

// ImportOpeningBillsHandler lands an opening_bills chunk row by row (ADR 0081): a customer's open bill
// or opening difference becomes an Orders opening receivable, a supplier's a Purchase opening payable
// (through the bridge), each posted once per source key (the ledger's claim), all in one transaction
// with the chunk's ledger steps and its event.
type ImportOpeningBillsHandler struct {
	uow         pg.TenantUnitOfWork
	receivables openingreceivable.Repository
	accounts    customeraccount.Repository
	rules       CreditRulesReader
	payables    OpeningPayables
	ledger      bulkimport.Ledger
	events      OutboxEnqueuer
	budget      bulkimporthttp.Limiter
	now         func() time.Time
	newID       func() string
	newChunkID  func() uuid.UUID
}

// NewImportOpeningBillsHandler wires the handler; every dependency is required.
func NewImportOpeningBillsHandler(uow pg.TenantUnitOfWork, receivables openingreceivable.Repository, accounts customeraccount.Repository,
	rules CreditRulesReader, payables OpeningPayables, ledger bulkimport.Ledger, events OutboxEnqueuer, budget bulkimporthttp.Limiter,
	now func() time.Time, newID func() string, newChunkID func() uuid.UUID,
) ImportOpeningBillsHandler {
	if uow == nil || receivables == nil || accounts == nil || rules == nil || payables == nil || ledger == nil || events == nil ||
		budget == nil || now == nil || newID == nil || newChunkID == nil {
		panic("command: NewImportOpeningBillsHandler requires every dependency")
	}
	return ImportOpeningBillsHandler{uow: uow, receivables: receivables, accounts: accounts, rules: rules, payables: payables,
		ledger: ledger, events: events, budget: budget, now: now, newID: newID, newChunkID: newChunkID}
}

// Handle runs a dry run (reads only: every row's state), a commit (one tenant transaction: triage, the
// row rules, the parties' links, the receivables then the payables, the ledger's claims then holds,
// one event) or a retry (the same steps inside the caller's transaction, holding nothing). A commit
// without a command id is [bulkimport.ErrCommandIDRequired]; a key another commit claimed meanwhile is
// the ledger's [bulkimport.ErrConflict]; any failure of either side fails the chunk whole.
func (h ImportOpeningBillsHandler) Handle(ctx context.Context, cmd ImportOpeningBillsCommand) (bulkimport.LandingResult, error) {
	if err := bulkimporthttp.Begin(h.budget, bulkimporthttp.Start{Tenant: tenancy.ID(cmd.TenantID.String()), Actor: cmd.Actor,
		ImportID: cmd.Request.ImportID, DryRun: cmd.Request.DryRun, Retry: cmd.Retry, CommandID: cmd.CommandID}); err != nil {
		return bulkimport.LandingResult{}, err
	}
	if cmd.Retry {
		if err := pg.RequireTx(ctx); err != nil {
			return bulkimport.LandingResult{}, err
		}
		return h.land(ctx, cmd)
	}
	if cmd.Request.DryRun {
		return h.land(ctx, cmd)
	}
	var res bulkimport.LandingResult
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		var err error
		res, err = h.land(ctx, cmd)
		return err
	})
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	return res, nil
}

// land decides every row and, unless it is a dry run, writes the chunk.
func (h ImportOpeningBillsHandler) land(ctx context.Context, cmd ImportOpeningBillsCommand) (bulkimport.LandingResult, error) {
	req := cmd.Request
	kind := bulkimport.KindOpeningReceivables
	tid := tenancy.ID(cmd.TenantID.String())
	keys := make([]string, len(req.Rows))
	for i, r := range req.Rows {
		keys[i] = r.Key
	}
	known, err := h.ledger.Known(ctx, tid, kind, keys)
	if err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("opening bills import: known keys: %w", err)
	}
	rules, err := h.rules.CreditRules(ctx, cmd.TenantID)
	if err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("opening bills import: credit rules: %w", err)
	}
	today := expiry.BusinessDay(h.now(), rules.OffsetMinutes)
	rows := bulkimport.Triage(kind, bulkimport.TriageImport(req.ImportID, cmd.Retry), req.Rows, known, req.AssumeKeys[kind])
	bills := make(map[int]billRow, len(rows))
	for i := range rows {
		if rows[i].State == "" {
			bills[i] = normaliseBill(req.Rows[i], today)
		}
	}
	parties, err := h.parents(ctx, tid, req, bills)
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	for i, b := range bills {
		if b.party != "" && b.partyKey != "" {
			id, reason := parties[b.party].Link(bulkimport.Ref{Kind: b.party.parentKind(), SourceKey: b.partyKey})
			if reason != nil {
				reason.Field = fieldPartyKey
				b.reasons = append(b.reasons, *reason)
			}
			b.partyID = id
		}
		bills[i] = b
	}
	clashes, err := h.clashes(ctx, cmd.TenantID, req.Rows, bills)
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
	}
	if req.DryRun {
		if _, err := bulkimport.HoldToFix(req.Rows, rows, nil); err != nil { // the notes a commit's holds add
			return bulkimport.LandingResult{}, err
		}
		return bulkimport.LandingResult{ImportID: req.ImportID, Rows: rows}, nil
	}
	if err := h.write(ctx, cmd, rules, rows, bills, clashes); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: req.ImportID, Rows: rows}, nil
}

// naturalKey is a bill's natural key as the chunk compares its rows (final review I1): the party (by
// its source key, which a dry run may only assume), the entry, and for a bill its number and date.
type naturalKey struct {
	party            partyKind
	partyKey, number string
	kind             openingreceivable.Kind
	billDate         time.Time
}

// natural is b's natural key in the chunk.
func (b billRow) natural() naturalKey {
	k := naturalKey{party: b.party, partyKey: b.partyKey, kind: b.kind}
	if b.kind == openingreceivable.KindBill {
		k.number, k.billDate = b.number, b.billDate
	}
	return k
}

// clashField is the row member a clash of b names: a bill's number, a difference's entry.
func (b billRow) clashField() string {
	if b.kind == openingreceivable.KindDifference {
		return fieldEntry
	}
	return fieldBillNumber
}

// clashes marks to fix every bill whose natural key (a bill: its party, number and bill date; a
// difference: its party) an opening already posted holds, under another source key (clashes_with
// naming the record), or an earlier row of the chunk takes (clashes_with naming that row; the commit
// adds its record). It answers the in-chunk clashes, row → the earlier row. A party a dry run only
// assumes has no record to read against.
func (h ImportOpeningBillsHandler) clashes(ctx context.Context, tid tenant.ID, rs []ImportOpeningBillRow, bills map[int]billRow) (map[int]int, error) {
	var (
		customerKeys []openingreceivable.Key
		supplierKeys []SupplierBillKey
	)
	for _, b := range bills {
		switch {
		case len(b.reasons) > 0 || b.partyID == "":
		case b.party == partySupplier:
			supplierKeys = append(supplierKeys, b.supplierKey())
		default:
			customerKeys = append(customerKeys, openingreceivable.KeyOf(b.partyID, b.kind, b.number, b.billDate))
		}
	}
	posted, err := h.receivables.ListIDsByKey(ctx, tid, customerKeys)
	if err != nil {
		return nil, fmt.Errorf("opening bills import: posted receivables: %w", err)
	}
	payables := map[SupplierBillKey]string{}
	if len(supplierKeys) > 0 {
		if payables, err = h.payables.IDsByKey(ctx, tid, supplierKeys); err != nil {
			return nil, fmt.Errorf("opening bills import: posted payables: %w", err)
		}
	}
	first := map[naturalKey]int{}
	inChunk := map[int]int{}
	for i := range rs {
		b, ok := bills[i]
		if !ok || len(b.reasons) > 0 {
			continue
		}
		recordID := ""
		if b.partyID != "" && b.party == partySupplier {
			recordID = payables[b.supplierKey()]
		} else if b.partyID != "" {
			recordID = posted[openingreceivable.KeyOf(b.partyID, b.kind, b.number, b.billDate)].String()
		}
		reason := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: b.clashField()}
		switch j, earlier := first[b.natural()]; {
		case recordID != "":
			reason.RecordID = recordID
		case earlier:
			reason.Ref = &bulkimport.Ref{Kind: bulkimport.KindOpeningReceivables, SourceKey: rs[j].Key}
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

// supplierKey is a supplier bill's natural key, as Purchase keys its opening payables.
func (b billRow) supplierKey() SupplierBillKey {
	k := SupplierBillKey{SupplierID: b.partyID, Kind: string(b.kind)}
	if b.kind == openingreceivable.KindBill {
		k.Number, k.BillDate = b.number, b.billDate
	}
	return k
}

// parents answers, per party kind, the parties the chunk's rows link to: the keys an import landed,
// and on a dry run the keys its earlier sheets are taken to have landed (assume_keys).
func (h ImportOpeningBillsHandler) parents(ctx context.Context, tid tenancy.ID, req bulkimport.LandingRequest[ImportOpeningBillRow],
	bills map[int]billRow,
) (map[partyKind]bulkimport.Parents, error) {
	keys := map[partyKind][]string{}
	for _, b := range bills {
		if b.party != "" && bulkimport.SourceKeyCode(b.partyKey) == "" {
			keys[b.party] = append(keys[b.party], b.partyKey)
		}
	}
	out := make(map[partyKind]bulkimport.Parents, 2)
	for _, p := range []partyKind{partyCustomer, partySupplier} {
		parents := bulkimport.Parents{Resolved: map[string]string{}, Assumed: map[string]bool{}}
		if len(keys[p]) > 0 {
			known, err := h.ledger.Known(ctx, tid, p.parentKind(), keys[p])
			if err != nil {
				return nil, fmt.Errorf("opening bills import: known %s: %w", p.parentKind(), err)
			}
			for k, v := range known {
				parents.Resolved[k] = v.RecordID
			}
		}
		for _, k := range req.AssumeKeys[p.parentKind()] {
			parents.Assumed[k] = true
		}
		out[p] = parents
	}
	return out, nil
}

// write lands the chunk inside the transaction on ctx: the receivables, then the payables (Purchase,
// through the bridge), then the ledger (claims, then the to-fix rows held, each in-chunk clash naming
// the record its earlier row posted; a retry holds nothing), then the chunk's one event.
func (h ImportOpeningBillsHandler) write(ctx context.Context, cmd ImportOpeningBillsCommand, rules CreditRules, rows []bulkimport.Landed,
	bills map[int]billRow, clashes map[int]int) error {
	at := h.now().UTC()
	importID := cmd.Request.ImportID
	customerTerms, supplierTerms, err := h.terms(ctx, cmd.TenantID, rules, bills)
	if err != nil {
		return err
	}
	by, operator := membership.ID(""), ""
	if cmd.Actor.MembershipID != uuid.Nil {
		by = membership.ID(cmd.Actor.MembershipID.String())
	}
	if cmd.Actor.OperatorPersonID != uuid.Nil {
		operator = cmd.Actor.OperatorPersonID.String()
	}
	var (
		receivables   []*openingreceivable.OpeningReceivable
		receivableIDs = []uuid.UUID{}
		supplierBills []SupplierBill
		supplierRows  []int
	)
	for i := range rows {
		b, ok := bills[i]
		if !ok {
			continue
		}
		if b.party == partySupplier {
			days, known := supplierTerms[b.partyID]
			if !known {
				return fmt.Errorf("opening bills import: supplier %s of %s is unknown to Purchase", b.partyID, rows[i].SourceKey)
			}
			supplierBills = append(supplierBills, SupplierBill{SupplierID: b.partyID, Kind: string(b.kind), Number: b.number,
				BillDate: b.billDate, DueOn: b.dueOn, TermsDays: days, BillAmountPaise: b.billAmountPaise, OpenPaise: b.openPaise})
			supplierRows = append(supplierRows, i)
			continue
		}
		rows[i].ID = h.newID()
		id, err := uuid.Parse(rows[i].ID)
		if err != nil {
			return fmt.Errorf("opening bills import: minted id %q: %w", rows[i].ID, err)
		}
		r, err := openingreceivable.New(openingreceivable.NewInput{
			ID: openingreceivable.ID(rows[i].ID), TenantID: cmd.TenantID, CustomerLeadID: b.partyID, Kind: b.kind, Number: b.number,
			BillDate: b.billDate, DueOn: b.dueOn, TermsDays: customerTerms(b.partyID), BillAmountPaise: b.billAmountPaise,
			OpenPaise: b.openPaise, ImportID: importID.String(), Actor: by, OperatorPersonID: operator, Now: at,
		})
		if err != nil {
			return fmt.Errorf("opening bills import: receivable of %s: %w", rows[i].SourceKey, err)
		}
		receivables = append(receivables, r)
		receivableIDs = append(receivableIDs, id)
	}
	if err := h.addReceivables(ctx, cmd.TenantID, receivables); err != nil {
		return err
	}
	payableIDs, err := h.landPayables(ctx, cmd, rows, supplierBills, supplierRows)
	if err != nil {
		return err
	}
	nameClashRecords(rows, clashes)
	holds, err := bulkimport.HoldToFix(cmd.Request.Rows, rows, nil)
	if err != nil {
		return err
	}
	facts, err := bulkimport.Commit(ctx, h.ledger, bulkimport.Chunk{Tenant: tenancy.ID(cmd.TenantID.String()), Actor: cmd.Actor,
		ImportID: importID, Kind: bulkimport.KindOpeningReceivables, FileName: cmd.Request.FileName, Retry: cmd.Retry,
		LastChunk: cmd.Request.LastChunk}, rows, holds, h.newChunkID(), at)
	if err != nil {
		return fmt.Errorf("opening bills import: %w", err)
	}
	evt := integrationevents.OpeningBillsImportedV1{ChunkFacts: facts, TenantID: cmd.TenantID.String(),
		ReceivableIDs: receivableIDs, PayableIDs: payableIDs}
	if err := h.events.EnqueueInTx(ctx, evt); err != nil {
		return fmt.Errorf("opening bills import: event: %w", err)
	}
	return nil
}

// addReceivables posts the customers' openings; a natural key another commit posted meanwhile (the
// unique index) is [bulkimport.ErrConflict], the import's 409.
func (h ImportOpeningBillsHandler) addReceivables(ctx context.Context, tid tenant.ID, rs []*openingreceivable.OpeningReceivable) error {
	if len(rs) == 0 {
		return nil
	}
	err := h.receivables.AddMany(ctx, tid, rs)
	if errors.Is(err, openingreceivable.ErrDuplicate) {
		err = fmt.Errorf("%w: %w", bulkimport.ErrConflict, err)
	}
	if err != nil {
		return fmt.Errorf("opening bills import: receivables: %w", err)
	}
	return nil
}

// nameClashRecords gives each in-chunk clash (row → the earlier row) the record its earlier row posted.
func nameClashRecords(rows []bulkimport.Landed, clashes map[int]int) {
	for i, j := range clashes {
		for k, r := range rows[i].Reasons {
			if r.Code == bulkimport.CodeClashesWith && r.Ref != nil {
				rows[i].Reasons[k].RecordID = rows[j].ID
			}
		}
	}
}

// landPayables posts the suppliers' bills through Purchase and gives each row its payable's id.
func (h ImportOpeningBillsHandler) landPayables(ctx context.Context, cmd ImportOpeningBillsCommand, rows []bulkimport.Landed,
	bills []SupplierBill, at []int) ([]uuid.UUID, error) {
	out := []uuid.UUID{}
	if len(bills) == 0 {
		return out, nil
	}
	got, err := h.payables.Land(ctx, cmd.TenantID, cmd.Actor, cmd.Request.ImportID.String(), bills)
	if err != nil {
		return nil, fmt.Errorf("opening bills import: payables: %w", err)
	}
	if len(got) != len(bills) {
		return nil, fmt.Errorf("opening bills import: payables: %d ids for %d bills", len(got), len(bills))
	}
	for j, i := range at {
		id, err := uuid.Parse(got[j])
		if err != nil {
			return nil, fmt.Errorf("opening bills import: payable id %q: %w", got[j], err)
		}
		rows[i].ID = got[j]
		out = append(out, id)
	}
	return out, nil
}

// terms reads what a missing due date is worked out from: a customer's account terms, else the
// company default (credit.default_terms_days), as customerTerms answers per lead; and each supplier's
// payment terms. rules are the company's, read once per chunk.
func (h ImportOpeningBillsHandler) terms(ctx context.Context, tid tenant.ID, rules CreditRules, bills map[int]billRow,
) (customerTerms func(leadID string) int, supplierTerms map[string]int, err error) {
	var leads, suppliers []string
	for _, b := range bills {
		if b.party == partySupplier {
			suppliers = append(suppliers, b.partyID)
		} else {
			leads = append(leads, b.partyID)
		}
	}
	supplierTerms = map[string]int{}
	if len(suppliers) > 0 {
		if supplierTerms, err = h.payables.SupplierTerms(ctx, tid, suppliers); err != nil {
			return nil, nil, fmt.Errorf("opening bills import: supplier terms: %w", err)
		}
	}
	if len(leads) == 0 {
		return func(string) int { return 0 }, supplierTerms, nil
	}
	own, err := h.accounts.ListTermsDays(ctx, tid, leads)
	if err != nil {
		return nil, nil, fmt.Errorf("opening bills import: account terms: %w", err)
	}
	return func(lead string) int {
		var terms *int
		if d, ok := own[lead]; ok {
			terms = &d
		}
		return customeraccount.TermsOr(terms, rules.DefaultTermsDays)
	}, supplierTerms, nil
}
