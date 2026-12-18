package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/assignmenthistory"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ImportLeadsCommand is one chunk of a leads import into TenantID by Actor; its members are
// [ImportCustomersCommand]'s.
type ImportLeadsCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportLeadRow]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	Released  bool
	ChunkID   uuid.UUID
}

// ImportLeadsHandler lands a chunk of the Leads sheet row by row as CRM leads at the stage the row says: every
// row ends created, incomplete (a gap field missing), already there, or to fix. bulkimport.Triage applies
// rules 1 to 3, a key already there being one a lead carries; a phone another lead holds, or an earlier row
// carries, is rule 4 (clashes_with: one phone is one lead, the row waits for a person). Owners are matched by
// mobile or email, never by name (the owner step the customers kind shares). A commit is one tenant
// transaction: the leads in one statement (their Registered event drains with them), then ONE LeadsImportedV1.
// The next step each row names (a note and a follow-up date) waits on its lead until the event's subscriber
// turns it into the lead's note and one reminder ([ApplyImportedLeadStepsHandler]).
type ImportLeadsHandler struct {
	uow        pg.TenantUnitOfWork
	leads      crmlead.Repository
	phones     crmlead.PhoneFinder
	held       HeldRowReader
	events     ImportEventEnqueuer
	now        func() time.Time
	newID      func() crmlead.ID
	newChunkID func() uuid.UUID
	ownerStep
}

// NewImportLeadsHandler wires the handler; every dependency is required, and a nil now panics (M2).
func NewImportLeadsHandler(uow pg.TenantUnitOfWork, leads crmlead.Repository, phones crmlead.PhoneFinder, held HeldRowReader,
	events ImportEventEnqueuer, now func() time.Time, newID func() crmlead.ID, newChunkID func() uuid.UUID,
) ImportLeadsHandler {
	if uow == nil || leads == nil || phones == nil || held == nil || events == nil || now == nil || newID == nil || newChunkID == nil {
		panic("command: NewImportLeadsHandler all dependencies required")
	}
	return ImportLeadsHandler{uow: uow, leads: leads, phones: phones, held: held, events: events, now: now,
		newID: newID, newChunkID: newChunkID}
}

// WithOwners wires the owner step of the import: see [ImportCustomersHandler.WithOwners].
func (h ImportLeadsHandler) WithOwners(dir OwnerDirectory, history assignmenthistory.Repository, newHistoryID func() assignmenthistory.ID) ImportLeadsHandler {
	h.ownerStep = newOwnerStep(dir, history, newHistoryID)
	return h
}

// Handle lands the chunk and answers every row's outcome, in row order ([bulkimport.RunChunk]).
func (h ImportLeadsHandler) Handle(ctx context.Context, cmd ImportLeadsCommand) (bulkimport.LandingResult, error) {
	return bulkimport.RunChunk(ctx, bulkimport.ChunkSteps[ImportLeadRow]{Kind: bulkimport.KindLeads,
		InTenantTx: h.uow.WithinTenantTx,
		Read: func(ctx context.Context, tid string, rowID uuid.UUID) (bulkimport.HeldRowView, error) {
			return h.held.HeldRow(ctx, tenant.ID(tid), rowID)
		},
		Conflict: keyTaken,
		Dry: func(ctx context.Context, req bulkimport.LandingRequest[ImportLeadRow]) ([]bulkimport.Landed, error) {
			out, _, _, err := h.decide(ctx, cmd.TenantID, cmd.Actor, req, decideDry, h.now())
			return out, err
		},
		Land: func(ctx context.Context, req bulkimport.LandingRequest[ImportLeadRow], retry *bulkimport.RetryOf) ([]bulkimport.Landed, error) {
			return h.land(ctx, cmd, req, retry, h.now())
		}},
		bulkimport.ChunkIn[ImportLeadRow]{TenantID: cmd.TenantID.String(), Actor: cmd.Actor, Request: cmd.Request, CommandID: cmd.CommandID, Retry: cmd.Retry,
			Released: cmd.Released})
}

// land writes what decide judged, in the transaction on ctx.
func (h ImportLeadsHandler) land(ctx context.Context, cmd ImportLeadsCommand, req bulkimport.LandingRequest[ImportLeadRow], retry *bulkimport.RetryOf, now time.Time) ([]bulkimport.Landed, error) {
	out, made, holds, err := h.decide(ctx, cmd.TenantID, cmd.Actor, req, landMode(retry != nil), now)
	if err != nil {
		return nil, err
	}
	if err := h.leads.AddMany(ctx, cmd.TenantID, made); err != nil {
		return nil, err
	}
	if err := h.recordOwners(ctx, cmd.TenantID, made, req.ImportID, now); err != nil {
		return nil, err
	}
	chunk := bulkimport.Chunk{Tenant: tenancy.ID(cmd.TenantID.String()), Actor: cmd.Actor, ImportID: req.ImportID,
		Kind: bulkimport.KindLeads, FileName: req.FileName, LastChunk: req.LastChunk, Retry: retry != nil}
	var retried []bulkimport.RetriedRow
	if retry != nil {
		chunk.CascadeKinds = retry.CascadeKinds
		retried = bulkimport.RetriedRows(retry.Rows, out)
	}
	chunkID := cmd.ChunkID
	if chunkID == uuid.Nil {
		chunkID = h.newChunkID()
	}
	tid, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return nil, fmt.Errorf("import leads: tenant id: %w", err)
	}
	leadIDs := make([]uuid.UUID, 0, len(made))
	for _, l := range made {
		id, err := uuid.Parse(l.ID().String())
		if err != nil {
			return nil, fmt.Errorf("import leads: lead id %q: %w", l.ID(), err)
		}
		leadIDs = append(leadIDs, id)
	}
	ev := integrationevents.LeadsImportedV1{ChunkFacts: bulkimport.ChunkFactsOf(chunk, out, holds, retried, chunkID, now), TenantIDClaim: tid, LeadIDs: leadIDs}
	if err := h.events.EnqueueInTx(ctx, ev); err != nil {
		return nil, fmt.Errorf("import leads: enqueue: %w", err)
	}
	return out, nil
}

// decide judges every row of the chunk and builds the leads of the rows that land, in row order, and the
// to-fix rows as the inbox would hold them (none on a retry). It reads only. author is the importing member or
// operator.
func (h ImportLeadsHandler) decide(ctx context.Context, tenantID tenant.ID, author bulkimport.Actor, req bulkimport.LandingRequest[ImportLeadRow], mode decideMode, now time.Time) ([]bulkimport.Landed, []*crmlead.CrmLead, []bulkimport.Held, error) {
	retry := mode == decideRetry
	rows := req.Rows
	keys := make([]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, r.Key)
	}
	known, err := h.known(ctx, tenantID, keys)
	if err != nil {
		return nil, nil, nil, err
	}
	out := bulkimport.Triage(bulkimport.KindLeads, bulkimport.TriageImport(req.ImportID, retry), rows, known, req.AssumeKeys[bulkimport.KindLeads])
	parsed := make(map[int]leadRow, len(rows))
	for i := range rows {
		if out[i].State != "" {
			continue
		}
		l := normaliseLead(rows[i])
		out[i].Notes = l.notes
		if len(l.reasons) > 0 {
			out[i].State, out[i].Reasons = bulkimport.StateToFix, l.reasons
			continue
		}
		parsed[i] = l
	}
	taken, err := bulkimport.NewTaken(mode == decideDry, req.AssumeTaken).Confirm(ctx, req.ImportID,
		func(ctx context.Context, keys []string) (map[string]bulkimport.Known, error) {
			return h.known(ctx, tenantID, keys)
		})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("import leads: %w", err)
	}
	if err := h.clashPhones(ctx, tenantID, rows, out, parsed, taken); err != nil {
		return nil, nil, nil, err
	}
	var made []*crmlead.CrmLead
	for i := range rows {
		l, ok := parsed[i]
		if !ok {
			continue
		}
		origin, err := bulkimport.NewOrigin(req.ImportID, rows[i].Key)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("import leads: row %d: %w", i, err)
		}
		lead, err := crmlead.NewImportedLead(h.newID(), tenantID, l.profile, origin, l.state, bulkimport.AuthorOf(author), author.OperatorPersonID, now)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("import leads: row %d: %w", i, err)
		}
		made = append(made, lead)
		out[i].ID, out[i].MissingFields, out[i].Notes = lead.ID().String(), lead.MissingFields(), l.notes
		out[i].State = bulkimport.StateCreated
		if p := l.profile.PhoneE164; p != "" {
			out[i].Takes = []string{bulkimport.TakenValue(fieldPhone, p)}
		}
		if len(out[i].MissingFields) > 0 {
			out[i].State = bulkimport.StateIncomplete
		}
	}
	if err := h.settleOwners(ctx, tenantID, req.ImportID, func(i int) (string, string) { return rows[i].OwnerMobile, rows[i].OwnerEmail }, out, made, now); err != nil {
		return nil, nil, nil, err
	}
	noteStepsWaiting(author, parsed, out)
	if retry {
		return out, made, nil, nil
	}
	holds, err := bulkimport.HoldToFix(rows, out, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	return out, made, holds, nil
}

// known is the leads that carry keys, and the import that landed each.
func (h ImportLeadsHandler) known(ctx context.Context, tid tenant.ID, keys []string) (map[string]bulkimport.Known, error) {
	there, err := h.leads.ListIDsBySourceKeys(ctx, tid, bulkimport.KindLeads, bulkimport.StorableKeys(keys))
	if err != nil {
		return nil, fmt.Errorf("import leads: known keys: %w", err)
	}
	known := make(map[string]bulkimport.Known, len(there))
	for k, r := range there {
		known[k] = bulkimport.Known{RecordID: r.ID.String(), ImportID: r.ImportID}
	}
	return known, nil
}

// clashPhones is rule 4 for a lead's phone: one phone is one lead, so a row whose phone another lead holds
// (clashes_with, naming the lead), or an earlier row of the workbook carries (an earlier chunk's row from taken,
// else an earlier row of the chunk: clashes_with, naming that row), is to fix; the first row to claim it lands.
// A dry run and a commit name the same.
func (h ImportLeadsHandler) clashPhones(ctx context.Context, tid tenant.ID, rows []ImportLeadRow, out []bulkimport.Landed,
	parsed map[int]leadRow, taken bulkimport.Taken,
) error {
	var phones []string
	for i := range rows {
		if l, ok := parsed[i]; ok && l.profile.PhoneE164 != "" {
			phones = append(phones, l.profile.PhoneE164)
		}
	}
	if len(phones) == 0 {
		return nil
	}
	holders, err := h.phones.ListByPhones(ctx, tid, phones)
	if err != nil {
		return fmt.Errorf("import leads: phones taken: %w", err)
	}
	first := map[string]int{}
	for i := range rows {
		l, ok := parsed[i]
		if !ok || l.profile.PhoneE164 == "" {
			continue
		}
		reason := bulkimport.Reason{Code: bulkimport.CodeClashesWith, Field: fieldPhone}
		holder, held := holders[l.profile.PhoneE164]
		if earlier := taken.First(bulkimport.KindLeads, bulkimport.TakenValue(fieldPhone, l.profile.PhoneE164), holder.String()); earlier != nil {
			reason.Ref = earlier
		} else if j, ok := first[l.profile.PhoneE164]; ok {
			reason.Ref = &bulkimport.Ref{Kind: bulkimport.KindLeads, SourceKey: rows[j].Key}
		} else if held {
			reason.RecordID = holder.String()
		} else {
			first[l.profile.PhoneE164] = i
			continue
		}
		out[i].State, out[i].Reasons = bulkimport.StateToFix, []bulkimport.Reason{reason}
		delete(parsed, i)
	}
	return nil
}

// noteNextStepWaitingForOwner is the note of a lead whose note or follow-up waits for its owner: a staff import files the
// step under no member, so it is written when the owner is given the lead.
const noteNextStepWaitingForOwner = "next_step_waiting_for_owner"

// noteStepsWaiting adds noteNextStepWaitingForOwner to each landed row of a staff import (no importing member) that
// carries a note or a next follow-up and has no owner yet.
func noteStepsWaiting(author bulkimport.Actor, parsed map[int]leadRow, out []bulkimport.Landed) {
	if bulkimport.AuthorOf(author) != "" {
		return
	}
	for i, l := range parsed {
		if out[i].ID == "" || out[i].AssigneeMembershipID != "" || (l.state.PendingNote == "" && l.state.PendingFollowUpAt.IsZero()) {
			continue
		}
		out[i].Notes = append(out[i].Notes, completeness.Note{Field: fieldNotes, Code: noteNextStepWaitingForOwner})
	}
}
