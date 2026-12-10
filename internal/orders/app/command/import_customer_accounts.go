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

// ErrCustomerPhoneTaken is what [CustomerLeads.AddImported] answers when a customer's phone is held
// by a lead the chunk's check did not see (a lead written since, by another transaction).
var ErrCustomerPhoneTaken = errors.New("orders: an imported customer's phone is held by another lead")

// ImportedCustomer is one customer of a chunk as CRM lands it: the lead id Orders minted (its
// account names it) and the profile, in plain fields.
type ImportedCustomer struct {
	LeadID  string
	Profile CustomerProfile
}

// CustomerLeads is CRM as a customer_accounts import sees it, bound in cmd/internal/bridges. Both
// methods join the transaction on ctx (the chunk's); AddImported refuses to run without one
// (pg.ErrNoActiveTx), so the leads and their accounts commit or roll back together.
type CustomerLeads interface {
	// PhonesTaken answers, for each of phones (E.164) some lead of the company holds (purchased leads
	// included), the oldest such lead's id.
	PhonesTaken(ctx context.Context, tenantID tenant.ID, phones []string) (map[string]string, error)
	// AddImported lands leads as converted customers of source imported, carrying importID, authored
	// by actor; a phone another lead holds is [ErrCustomerPhoneTaken] and lands none.
	AddImported(ctx context.Context, tenantID tenant.ID, actor bulkimport.Actor, importID string, leads []ImportedCustomer) error
}

// ImportCustomerAccountsCommand is one chunk of a customer_accounts import into TenantID; the port
// builds Actor (a member, or the operator of an impersonation session). Retry marks a row the Import
// inbox retries: it joins the caller's transaction, holds nothing and spends no budget.
type ImportCustomerAccountsCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportCustomerRow]
	CommandID uuid.UUID
	Retry     bool
}

// ImportCustomerAccountsHandler lands a customer_accounts chunk row by row (ADR 0081): each customer
// becomes a CRM lead (converted, source imported) and, when the row sets credit terms or a limit, an
// Orders customer account, in one transaction with the chunk's ledger steps and its event.
type ImportCustomerAccountsHandler struct {
	uow        pg.TenantUnitOfWork
	leads      CustomerLeads
	accounts   customeraccount.Repository
	ledger     bulkimport.Ledger
	events     OutboxEnqueuer
	budget     bulkimport.Limiter
	now        func() time.Time
	newLeadID  func() string
	newChunkID func() uuid.UUID
}

// NewImportCustomerAccountsHandler wires the handler; every dependency is required.
func NewImportCustomerAccountsHandler(uow pg.TenantUnitOfWork, leads CustomerLeads, accounts customeraccount.Repository,
	ledger bulkimport.Ledger, events OutboxEnqueuer, budget bulkimport.Limiter, now func() time.Time,
	newLeadID func() string, newChunkID func() uuid.UUID,
) ImportCustomerAccountsHandler {
	if uow == nil || leads == nil || accounts == nil || ledger == nil || events == nil || budget == nil ||
		now == nil || newLeadID == nil || newChunkID == nil {
		panic("command: NewImportCustomerAccountsHandler requires every dependency")
	}
	return ImportCustomerAccountsHandler{uow: uow, leads: leads, accounts: accounts, ledger: ledger, events: events,
		budget: budget, now: now, newLeadID: newLeadID, newChunkID: newChunkID}
}

// Handle runs a dry run (reads only: every row's state), a commit (one tenant transaction: triage,
// the row rules, the leads then the accounts, the ledger's claims then holds, one event) or a retry
// (the same steps inside the caller's transaction, holding nothing). A commit without a command id is
// [bulkimport.ErrCommandIDRequired]; a phone taken by a lead written during the commit is retried
// once (the row then answers its clash), else [bulkimport.ErrConflict]; in a retry, whose transaction
// the refused insert spoilt, it is [bulkimport.ErrConflict] at once. A phone a lead held before the
// chunk is that row's clash in all three.
func (h ImportCustomerAccountsHandler) Handle(ctx context.Context, cmd ImportCustomerAccountsCommand) (bulkimport.LandingResult, error) {
	if cmd.Retry {
		if cmd.Request.ImportID == uuid.Nil {
			return bulkimport.LandingResult{}, bulkimport.ErrRetryWithoutImport
		}
		if err := pg.RequireTx(ctx); err != nil {
			return bulkimport.LandingResult{}, err
		}
		res, err := h.land(ctx, cmd)
		if errors.Is(err, ErrCustomerPhoneTaken) {
			// the refused insert spoilt the inbox's transaction: it cannot run the chunk again; its caller may
			return bulkimport.LandingResult{}, fmt.Errorf("%w: %w", bulkimport.ErrConflict, err)
		}
		return res, err
	}
	if !cmd.Request.DryRun && cmd.CommandID == uuid.Nil {
		return bulkimport.LandingResult{}, bulkimport.ErrCommandIDRequired
	}
	if err := bulkimport.Spend(h.budget, tenancy.ID(cmd.TenantID.String())); err != nil {
		return bulkimport.LandingResult{}, err
	}
	if cmd.Request.DryRun {
		return h.land(ctx, cmd)
	}
	var res bulkimport.LandingResult
	for attempt := 1; ; attempt++ {
		err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
			var err error
			res, err = h.land(ctx, cmd)
			return err
		})
		switch {
		case err == nil:
			return res, nil
		case errors.Is(err, ErrCustomerPhoneTaken) && attempt == 1:
			continue
		case errors.Is(err, ErrCustomerPhoneTaken):
			return bulkimport.LandingResult{}, fmt.Errorf("%w: %w", bulkimport.ErrConflict, err)
		default:
			return bulkimport.LandingResult{}, err
		}
	}
}

// land decides every row and, unless it is a dry run, writes the chunk.
func (h ImportCustomerAccountsHandler) land(ctx context.Context, cmd ImportCustomerAccountsCommand) (bulkimport.LandingResult, error) {
	req := cmd.Request
	kind := bulkimport.KindCustomerAccounts
	tid := tenancy.ID(cmd.TenantID.String())
	keys := make([]string, len(req.Rows))
	for i, r := range req.Rows {
		keys[i] = r.Key
	}
	known, err := h.ledger.Known(ctx, tid, kind, keys)
	if err != nil {
		return bulkimport.LandingResult{}, fmt.Errorf("orders import: known keys: %w", err)
	}
	rows := bulkimport.Triage(kind, bulkimport.TriageImport(req.ImportID, cmd.Retry), req.Rows, known, req.AssumeKeys[kind])
	customers := make(map[int]customerRow, len(rows))
	for i := range rows {
		if rows[i].State != "" {
			continue
		}
		c := normaliseCustomer(req.Rows[i])
		rows[i].Notes = c.notes
		if len(c.reasons) > 0 {
			rows[i].State, rows[i].Reasons = bulkimport.StateToFix, c.reasons
			continue
		}
		customers[i] = c
	}
	if err := h.refuseTakenPhones(ctx, cmd.TenantID, req, rows, customers); err != nil {
		return bulkimport.LandingResult{}, err
	}
	for i := range rows {
		if c, ok := customers[i]; ok {
			rows[i].MissingFields = c.gaps()
			rows[i].State = bulkimport.StateCreated
			if len(rows[i].MissingFields) > 0 {
				rows[i].State = bulkimport.StateIncomplete
			}
			if !req.DryRun {
				rows[i].ID = h.newLeadID()
			}
		}
	}
	nameRepeatedPhones(rows, customers)
	holds, err := holdToFix(req.Rows, rows)
	if err != nil {
		return bulkimport.LandingResult{}, err
	}
	if req.DryRun {
		return bulkimport.LandingResult{ImportID: req.ImportID, Rows: rows}, nil
	}
	if cmd.Retry {
		holds = nil // a retry holds nothing: its row is the inbox's already
	}
	if err := h.write(ctx, cmd, rows, customers, holds); err != nil {
		return bulkimport.LandingResult{}, err
	}
	return bulkimport.LandingResult{ImportID: req.ImportID, Rows: rows}, nil
}

// refuseTakenPhones turns a customer whose phone another lead holds into a to-fix row naming that
// lead (clashes_with), and a phone an earlier row of the chunk carries into one naming that row: one
// phone is one customer. An earlier chunk's customer is a lead by now, so it is named like any other.
func (h ImportCustomerAccountsHandler) refuseTakenPhones(ctx context.Context, tid tenant.ID,
	req bulkimport.LandingRequest[ImportCustomerRow], rows []bulkimport.Landed, customers map[int]customerRow,
) error {
	var phones []string
	for i := range rows {
		if c, ok := customers[i]; ok && c.profile.Phone != "" {
			phones = append(phones, c.profile.Phone)
		}
	}
	if len(phones) == 0 {
		return nil
	}
	taken, err := h.leads.PhonesTaken(ctx, tid, phones)
	if err != nil {
		return fmt.Errorf("orders import: phones taken: %w", err)
	}
	first := map[string]int{}
	for i := range rows {
		c, ok := customers[i]
		if !ok || c.profile.Phone == "" {
			continue
		}
		reason := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: fieldPhone}
		if holder, ok := taken[c.profile.Phone]; ok {
			reason.RecordID = holder
		} else if j, ok := first[c.profile.Phone]; ok {
			reason.Ref = &bulkimport.Ref{Kind: bulkimport.KindCustomerAccounts, SourceKey: req.Rows[j].Key}
		} else {
			first[c.profile.Phone] = i
			continue
		}
		rows[i].State, rows[i].Reasons = bulkimport.StateToFix, []bulkimport.Reason{reason}
		delete(customers, i)
	}
	return nil
}

// nameRepeatedPhones gives a to-fix row that repeats an earlier row's phone that row's new lead id
// (a commit), so the inbox names the record it clashes with.
func nameRepeatedPhones(rows []bulkimport.Landed, customers map[int]customerRow) {
	byKey := map[string]string{}
	for i := range rows {
		if _, ok := customers[i]; ok {
			byKey[rows[i].SourceKey] = rows[i].ID
		}
	}
	for i := range rows {
		for j, r := range rows[i].Reasons {
			if r.Code == bulkimport.CodeClashesWith && r.Ref != nil && r.RecordID == "" {
				rows[i].Reasons[j].RecordID = byKey[r.Ref.SourceKey]
			}
		}
	}
}

// write lands the chunk inside the transaction on ctx: the leads first, then their accounts, then
// the ledger (claims, then holds; a retry holds nothing, so its holds are nil), then the chunk's one
// event.
func (h ImportCustomerAccountsHandler) write(ctx context.Context, cmd ImportCustomerAccountsCommand, rows []bulkimport.Landed,
	customers map[int]customerRow, holds []bulkimport.Held) error {
	at := h.now().UTC()
	importID := cmd.Request.ImportID
	var (
		leads    []ImportedCustomer
		accounts []*customeraccount.Account
		leadIDs  []uuid.UUID
	)
	by := membership.ID("")
	if cmd.Actor.MembershipID != uuid.Nil {
		by = membership.ID(cmd.Actor.MembershipID.String())
	}
	for i, r := range rows {
		c, ok := customers[i]
		if !ok {
			continue
		}
		leads = append(leads, ImportedCustomer{LeadID: r.ID, Profile: c.profile})
		id, err := uuid.Parse(r.ID)
		if err != nil {
			return fmt.Errorf("orders import: minted lead id %q: %w", r.ID, err)
		}
		leadIDs = append(leadIDs, id)
		if !c.hasAccount() {
			continue
		}
		a, err := customeraccount.NewImported(cmd.TenantID, r.ID, c.termsDays, c.limitPaise, by, cmd.Actor.OperatorPersonID, at)
		if err != nil {
			return fmt.Errorf("orders import: account of %s: %w", r.SourceKey, err)
		}
		accounts = append(accounts, a)
	}
	if err := h.leads.AddImported(ctx, cmd.TenantID, cmd.Actor, importID.String(), leads); err != nil {
		return fmt.Errorf("orders import: customers: %w", err)
	}
	if len(accounts) > 0 {
		if err := h.accounts.AddMany(ctx, cmd.TenantID, accounts); err != nil {
			return fmt.Errorf("orders import: accounts: %w", err)
		}
	}
	held, err := h.ledger.Land(ctx, tenancy.ID(cmd.TenantID.String()), importID, bulkimport.KindCustomerAccounts, cmd.Actor,
		bulkimport.LandingOf(rows, holds))
	if err != nil {
		return fmt.Errorf("orders import: ledger: %w", err)
	}
	created, incomplete, alreadyThere, _ := bulkimport.Tally(rows)
	evt := integrationevents.CustomerAccountsImportedV1{
		ChunkFacts: bulkimport.ChunkFacts{
			ImportID: importID, ChunkID: h.newChunkID(), Kind: bulkimport.KindCustomerAccounts,
			FileName: cmd.Request.FileName, ActorMembershipID: cmd.Actor.MembershipID, OperatorPersonID: cmd.Actor.OperatorPersonID,
			Created: created + incomplete, Incomplete: incomplete, AlreadyThere: alreadyThere, Failed: held,
			Retry: cmd.Retry, LastChunk: cmd.Request.LastChunk, At: at,
		},
		TenantID: cmd.TenantID.String(),
		LeadIDs:  leadIDs,
	}
	if evt.LeadIDs == nil {
		evt.LeadIDs = []uuid.UUID{}
	}
	if err := h.events.EnqueueInTx(ctx, evt); err != nil {
		return fmt.Errorf("orders import: event: %w", err)
	}
	return nil
}

// holdToFix is the chunk's to-fix rows as the Import inbox keeps them (the row as sent, marshalled
// once, its reasons and the parent it waits for), each noting the members its held copy loses
// (U+0000, which the inbox's hold removes: bulkimport.HeldPayload) unless its reasons or notes name
// that member already, a dry run's rows too, so a dry run answers as its commit will. Every Orders
// kind (customer_accounts, opening_bills) holds through it.
func holdToFix[R any](sent []R, rows []bulkimport.Landed) ([]bulkimport.Held, error) { // arch-test:bare-any-generic — R is a kind's row DTO; it is only marshalled.
	var hs []bulkimport.Held
	for i := range rows {
		if rows[i].State != bulkimport.StateToFix {
			continue
		}
		payload, notes, err := bulkimport.HeldPayload(sent[i])
		if err != nil {
			return nil, fmt.Errorf("orders import: hold row %d: %w", i, err)
		}
		for _, n := range notes {
			if !rows[i].Names(n.Field) {
				rows[i].Notes = append(rows[i].Notes, n)
			}
		}
		hs = append(hs, bulkimport.Held{SourceKey: rows[i].SourceKey, Payload: payload, Reasons: rows[i].Reasons,
			WaitingFor: bulkimport.WaitingFor(rows[i].Reasons)})
	}
	return hs, nil
}
