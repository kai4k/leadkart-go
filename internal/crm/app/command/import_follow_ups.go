package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ImportFollowUpRow is one row of the lead follow-ups kind (leads workbook v1, the Follow-ups sheet): a call
// already made on a lead of the Leads sheet, every value a string, parsed here.
type ImportFollowUpRow struct {
	Key     string `json:"source_key"`
	LeadKey string `json:"lead_key"`
	Date    string `json:"date"`
	Outcome string `json:"outcome,omitzero"`
	Notes   string `json:"notes,omitzero"`
	// ByMobile and ByEmail name the member who made the call (matched as an owner is); ByName is the name the
	// file gave, kept when nobody matched.
	ByMobile string `json:"by_mobile,omitzero"`
	ByEmail  string `json:"by_email,omitzero"`
	ByName   string `json:"by_name,omitzero"`
}

// SourceKey is the row's source key, as sent (bulkimport.Keyed).
func (r ImportFollowUpRow) SourceKey() string { return r.Key }

// Label is the lead the call is on (bulkimport.Keyed): a row without one is `required` on lead_key.
func (r ImportFollowUpRow) Label() string { return r.LeadKey }

const (
	fieldLeadKey = "lead_key"
	fieldDate    = "date"
	fieldOutcome = "outcome"
	fieldByName  = "by_name"
	// noteMappedToOther is the note of an outcome label that is none of the catalogue's: the call lands as other.
	noteMappedToOther = "mapped_to_other"
	// followUpNotesMax is the call's notes bound, in bytes.
	followUpNotesMax = 4000
	// followUpByNameMax is the by_name bound, in characters.
	followUpByNameMax = 200
)

// callOutcomes are the outcome labels a workbook may carry, compared as [bulkimport.ChoiceKey] reads them.
//
//nolint:gochecknoglobals // read-only table
var callOutcomes = map[string]calllog.Outcome{
	"connected": calllog.OutcomeConnected, "noanswer": calllog.OutcomeNoAnswer, "busy": calllog.OutcomeBusy,
	"wrongnumber": calllog.OutcomeWrongNumber, "notinterested": calllog.OutcomeNotInterested,
	"interested": calllog.OutcomeInterested, "callbackrequested": calllog.OutcomeCallbackRequested,
	"converted": calllog.OutcomeConverted, "other": calllog.OutcomeOther,
}

// ImportFollowUpsCommand is one chunk of a lead follow-ups import; its members are [ImportCustomersCommand]'s.
type ImportFollowUpsCommand struct {
	TenantID  tenant.ID
	Actor     bulkimport.Actor
	Request   bulkimport.LandingRequest[ImportFollowUpRow]
	CommandID uuid.UUID
	Retry     *bulkimport.RetryOf
	Released  bool
	ChunkID   uuid.UUID
}

// ImportFollowUpsHandler lands a chunk of the Follow-ups sheet row by row as calls on leads: a row whose lead's key
// has not landed yet is to fix and waits for it (waiting_for the leads kind), landing by the cascade once the
// lead does. A call is filed under the member its by_mobile or by_email names, else the importer, and keeps the
// name the file gave when nobody matched. It records no CallLogged (a past call makes no callback reminder or
// first-call mark): the chunk's FollowUpsImportedV1 raises each lead's last contact. A commit is one tenant
// transaction.
type ImportFollowUpsHandler struct {
	uow        pg.TenantUnitOfWork
	calls      calllog.Repository
	leads      crmlead.Repository
	filers     crmlead.FilerFinder
	held       HeldRowReader
	events     ImportEventEnqueuer
	now        func() time.Time
	newID      func() calllog.ID
	newChunkID func() uuid.UUID
	members    OwnerDirectory
}

// NewImportFollowUpsHandler wires the handler; every dependency is required.
func NewImportFollowUpsHandler(uow pg.TenantUnitOfWork, calls calllog.Repository, leads crmlead.Repository, filers crmlead.FilerFinder, held HeldRowReader,
	events ImportEventEnqueuer, now func() time.Time, newID func() calllog.ID, newChunkID func() uuid.UUID,
) ImportFollowUpsHandler {
	if uow == nil || calls == nil || leads == nil || filers == nil || held == nil || events == nil || now == nil || newID == nil || newChunkID == nil {
		panic("command: NewImportFollowUpsHandler all dependencies required")
	}
	return ImportFollowUpsHandler{uow: uow, calls: calls, leads: leads, filers: filers, held: held, events: events, now: now, newID: newID, newChunkID: newChunkID}
}

// WithMembers wires the directory a row's by_mobile and by_email are matched in. Production always wires it; a
// handler without it refuses a row that names a member.
func (h ImportFollowUpsHandler) WithMembers(dir OwnerDirectory) ImportFollowUpsHandler {
	if dir == nil {
		panic("command: ImportFollowUpsHandler.WithMembers directory required")
	}
	h.members = dir
	return h
}

// Handle lands the chunk and answers every row's outcome, in row order ([bulkimport.RunChunk]).
func (h ImportFollowUpsHandler) Handle(ctx context.Context, cmd ImportFollowUpsCommand) (bulkimport.LandingResult, error) {
	return bulkimport.RunChunk(ctx, bulkimport.ChunkSteps[ImportFollowUpRow]{Kind: bulkimport.KindLeadFollowUps,
		InTenantTx: h.uow.WithinTenantTx,
		Read: func(ctx context.Context, tid string, rowID uuid.UUID) (bulkimport.HeldRowView, error) {
			return h.held.HeldRow(ctx, tenant.ID(tid), rowID)
		},
		Conflict: func(err error) bool { return errors.Is(err, calllog.ErrSourceKeyTaken) },
		Dry: func(ctx context.Context, req bulkimport.LandingRequest[ImportFollowUpRow]) ([]bulkimport.Landed, error) {
			out, _, _, _, err := h.decide(ctx, cmd.TenantID, cmd.Actor, req, decideDry, h.now())
			return out, err
		},
		Land: func(ctx context.Context, req bulkimport.LandingRequest[ImportFollowUpRow], retry *bulkimport.RetryOf) ([]bulkimport.Landed, error) {
			return h.land(ctx, cmd, req, retry, h.now())
		}},
		bulkimport.ChunkIn[ImportFollowUpRow]{TenantID: cmd.TenantID.String(), Actor: cmd.Actor, Request: cmd.Request, CommandID: cmd.CommandID, Retry: cmd.Retry,
			Released: cmd.Released})
}

func (h ImportFollowUpsHandler) land(ctx context.Context, cmd ImportFollowUpsCommand, req bulkimport.LandingRequest[ImportFollowUpRow], retry *bulkimport.RetryOf, now time.Time) ([]bulkimport.Landed, error) {
	out, made, touches, holds, err := h.decide(ctx, cmd.TenantID, cmd.Actor, req, landMode(retry != nil), now)
	if err != nil {
		return nil, err
	}
	if err := h.calls.AddMany(ctx, cmd.TenantID, made); err != nil {
		return nil, err
	}
	chunk := bulkimport.Chunk{Tenant: tenancy.ID(cmd.TenantID.String()), Actor: cmd.Actor, ImportID: req.ImportID,
		Kind: bulkimport.KindLeadFollowUps, FileName: req.FileName, LastChunk: req.LastChunk, Retry: retry != nil}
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
		return nil, fmt.Errorf("import follow-ups: tenant id: %w", err)
	}
	callIDs := make([]uuid.UUID, 0, len(made))
	for _, c := range made {
		id, err := uuid.Parse(c.ID().String())
		if err != nil {
			return nil, fmt.Errorf("import follow-ups: call id %q: %w", c.ID(), err)
		}
		callIDs = append(callIDs, id)
	}
	ev := integrationevents.FollowUpsImportedV1{ChunkFacts: bulkimport.ChunkFactsOf(chunk, out, holds, retried, chunkID, now), TenantIDClaim: tid, CallIDs: callIDs, Touches: touches}
	if err := h.events.EnqueueInTx(ctx, ev); err != nil {
		return nil, fmt.Errorf("import follow-ups: enqueue: %w", err)
	}
	return out, nil
}

// parsedCall is a row after the row rules.
type parsedCall struct {
	outcome calllog.Outcome
	notes   string
	at      time.Time
	by      rowOwner
	byName  string
	noted   []completeness.Note
}

// decide judges every row and builds the calls of the rows that land, in row order; it reads only.
func (h ImportFollowUpsHandler) decide(ctx context.Context, tenantID tenant.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[ImportFollowUpRow], mode decideMode, now time.Time,
) ([]bulkimport.Landed, []*calllog.CallLog, []integrationevents.FollowUpTouch, []bulkimport.Held, error) {
	retry := mode == decideRetry
	rows := req.Rows
	keys := make([]string, 0, len(rows))
	leadKeys := make([]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, r.Key)
		leadKeys = append(leadKeys, r.LeadKey)
	}
	there, err := h.calls.ListIDsBySourceKeys(ctx, tenantID, bulkimport.StorableKeys(keys))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("import follow-ups: known keys: %w", err)
	}
	known := make(map[string]bulkimport.Known, len(there))
	for k, r := range there {
		known[k] = bulkimport.Known{RecordID: r.ID.String(), ImportID: r.ImportID}
	}
	out := bulkimport.Triage(bulkimport.KindLeadFollowUps, bulkimport.TriageImport(req.ImportID, retry), rows, known, req.AssumeKeys[bulkimport.KindLeadFollowUps])
	parents, err := h.parents(ctx, tenantID, req, leadKeys)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	parsed := make(map[int]parsedCall, len(rows))
	leadOf := make(map[int]string, len(rows))
	for i := range rows {
		if out[i].State != "" {
			continue
		}
		id, reason := parents.Link(bulkimport.Ref{Kind: bulkimport.KindLeads, SourceKey: rows[i].LeadKey})
		if reason != nil {
			reason.Field = fieldLeadKey
			out[i].State, out[i].Reasons = bulkimport.StateToFix, []bulkimport.Reason{*reason}
			continue
		}
		p, reasons := normaliseFollowUp(rows[i], now)
		if len(reasons) > 0 {
			out[i].State, out[i].Reasons = bulkimport.StateToFix, reasons
			continue
		}
		out[i].Notes = p.noted
		parsed[i], leadOf[i] = p, id
	}
	matches, err := h.matchMembers(ctx, tenantID, parsed)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	importer := bulkimport.AuthorOf(actor)
	filers, err := h.filersOf(ctx, tenantID, parsed, leadOf, matches)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	var made []*calllog.CallLog
	var touches []integrationevents.FollowUpTouch
	for i := range rows {
		p, ok := parsed[i]
		if !ok {
			continue
		}
		by, byName := matches.memberOf(p.by.keys), p.byName
		if by != "" {
			byName = ""
		} else {
			by = filedUnder(filers[crmlead.ID(leadOf[i])], importer)
		}
		if by == "" { // nobody to file the call under: not the member, the lead's owner or creator, nor the importer
			out[i].State, out[i].Reasons = bulkimport.StateToFix, []bulkimport.Reason{{Code: bulkimport.CodeRequired, Field: "by_mobile"}}
			continue
		}
		out[i].Notes = append(out[i].Notes, p.by.notes...)
		if mode != decideDry {
			c, touch, err := h.fileCall(tenantID, req.ImportID, rows[i].Key, now, p, leadOf[i], by, byName)
			if err != nil {
				return nil, nil, nil, nil, fmt.Errorf("import follow-ups: row %d: %w", i, err)
			}
			made, touches = append(made, c), append(touches, touch...)
			out[i].ID = c.ID().String()
		}
		out[i].State = bulkimport.StateCreated
	}
	if retry {
		return out, made, touches, nil, nil
	}
	holds, err := bulkimport.HoldToFix(rows, out, nil)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return out, made, touches, holds, nil
}

// filedUnder is the member a call no one is named for is filed under: the lead's owner, else its creator, else the
// importer; "" when all three are empty.
func filedUnder(f crmlead.Filer, importer string) string {
	return cmp.Or(f.Assignee, f.Creator, importer)
}

// filersOf reads, in one statement, who the leads of the rows no member was matched for are filed under. A lead a dry
// run only assumes (its sheet lands in this import, so it has no id yet) has nobody to read: the dry run files its row
// under the importer; the commit, which runs after the lead landed, reads the lead's owner or creator.
func (h ImportFollowUpsHandler) filersOf(ctx context.Context, tenantID tenant.ID, parsed map[int]parsedCall, leadOf map[int]string, matches OwnerMatches) (map[crmlead.ID]crmlead.Filer, error) {
	var ids []crmlead.ID
	for i, p := range parsed {
		if leadOf[i] != "" && matches.memberOf(p.by.keys) == "" {
			ids = append(ids, crmlead.ID(leadOf[i]))
		}
	}
	out, err := h.filers.FilersOf(ctx, tenantID, ids)
	if err != nil {
		return nil, fmt.Errorf("import follow-ups: who the leads are filed under: %w", err)
	}
	return out, nil
}

// matchMembers finds the members the parsed rows name as the caller, by mobile or email.
func (h ImportFollowUpsHandler) matchMembers(ctx context.Context, tenantID tenant.ID, parsed map[int]parsedCall) (OwnerMatches, error) {
	var keySet crmlead.OwnerKeySet
	for _, p := range parsed {
		if p.by.keys.Mobile != "" {
			keySet.Mobiles = append(keySet.Mobiles, p.by.keys.Mobile)
		}
		if p.by.keys.Email != "" {
			keySet.Emails = append(keySet.Emails, p.by.keys.Email)
		}
	}
	if keySet.IsEmpty() {
		return OwnerMatches{}, nil
	}
	if h.members == nil {
		return OwnerMatches{}, errOwnersNotWired
	}
	m, err := h.members.MembersByOwnerKeys(ctx, tenantID, keySet)
	if err != nil {
		return OwnerMatches{}, fmt.Errorf("import follow-ups: members: %w", err)
	}
	return m, nil
}

// fileCall builds the call a landed row makes and the touch its lead gets (none when the lead id is not a UUID).
func (h ImportFollowUpsHandler) fileCall(tenantID tenant.ID, importID uuid.UUID, key string, now time.Time, p parsedCall, leadID, by, byName string,
) (*calllog.CallLog, []integrationevents.FollowUpTouch, error) {
	origin, err := bulkimport.NewOrigin(importID, key)
	if err != nil {
		return nil, nil, err
	}
	c, err := calllog.NewImported(h.newID(), tenantID, crmlead.ID(leadID), p.outcome, p.notes, by, byName, origin.ImportID.String(), origin.SourceKey, p.at, now)
	if err != nil {
		return nil, nil, err
	}
	var touches []integrationevents.FollowUpTouch
	if lid, err := uuid.Parse(leadID); err == nil {
		touches = append(touches, integrationevents.FollowUpTouch{LeadID: lid, At: p.at})
	}
	return c, touches, nil
}

// parents resolves the lead keys the rows name: the leads that carry them, and on a dry run the keys the run assumes.
func (h ImportFollowUpsHandler) parents(ctx context.Context, tid tenant.ID, req bulkimport.LandingRequest[ImportFollowUpRow], leadKeys []string) (bulkimport.Parents, error) {
	resolved := map[string]string{}
	if keys := bulkimport.StorableKeys(leadKeys); len(keys) > 0 {
		there, err := h.leads.ListIDsBySourceKeys(ctx, tid, bulkimport.KindLeads, keys)
		if err != nil {
			return bulkimport.Parents{}, fmt.Errorf("import follow-ups: leads by key: %w", err)
		}
		for k, r := range there {
			resolved[k] = r.ID.String()
		}
	}
	p := bulkimport.Parents{Resolved: resolved, Assumed: map[string]bool{}}
	for _, k := range req.AssumeKeys[bulkimport.KindLeads] {
		p.Assumed[k] = true
	}
	return p, nil
}

// normaliseFollowUp applies the row rules: the call time is required (a date, or a date and an HH:MM, in the past); an
// outcome that is none of the catalogue lands as other with a note; notes over the bound are left out with a note.
func normaliseFollowUp(r ImportFollowUpRow, now time.Time) (parsedCall, []bulkimport.Reason) {
	var p parsedCall
	var reasons []bulkimport.Reason
	s := strings.TrimSpace(r.Date)
	switch s {
	case "":
		reasons = append(reasons, bulkimport.Reason{Code: bulkimport.CodeRequired, Field: fieldDate})
	default:
		at, dateOnly, ok := readCallTime(s)
		if !ok || inFuture(at, dateOnly, now) {
			reasons = append(reasons, bulkimport.Reason{Code: bulkimport.CodeInvalid, Field: fieldDate})
		}
		if dateOnly && at.After(now) {
			at = now // today, before 10:00: the call happened already, so it is filed at the import
		}
		p.at = at
	}
	p.outcome = calllog.OutcomeOther
	if label := strings.TrimSpace(r.Outcome); label != "" {
		if o, ok := callOutcomes[bulkimport.ChoiceKey(label)]; ok {
			p.outcome = o
		} else {
			p.noted = append(p.noted, completeness.Note{Field: fieldOutcome, Code: noteMappedToOther, Original: label})
		}
	}
	notes := strings.TrimSpace(r.Notes)
	switch err := textlimit.Bytes(fieldNotes, notes, followUpNotesMax); {
	case err != nil:
		p.noted = append(p.noted, completeness.DroppedNote(fieldNotes, completeness.NoteTooLong, ""))
	case textlimit.NoNUL(fieldNotes, notes) != nil:
		p.noted = append(p.noted, completeness.DroppedNote(fieldNotes, completeness.NoteInvalidCharacters, ""))
	default:
		p.notes = notes
	}
	p.by = readOwner(r.ByMobile, r.ByEmail)
	p.byName = strings.TrimSpace(r.ByName)
	if textlimit.Chars(fieldByName, p.byName, followUpByNameMax) != nil || textlimit.NoNUL(fieldByName, p.byName) != nil {
		p.noted = append(p.noted, completeness.DroppedNote(fieldByName, completeness.NoteTooLong, ""))
		p.byName = ""
	}
	return p, reasons
}

// readCallTime reads YYYY-MM-DD (10:00 India time) or YYYY-MM-DD HH:MM, or RFC 3339.
func readCallTime(s string) (at time.Time, dateOnly, ok bool) {
	if d, ok := bulkimport.ParseDate(s); ok {
		return time.Date(d.Year(), d.Month(), d.Day(), followUpClockHour, 0, 0, 0, companyZone).UTC(), true, true
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04", s, companyZone); err == nil {
		return t.UTC(), false, true
	}
	t, err := time.Parse(time.RFC3339, s)
	return t.UTC(), false, err == nil
}

// inFuture reports whether a call read as at is after now: a date alone is compared by the company's day (a call dated
// today is never in the future), a time by the instant.
func inFuture(at time.Time, dateOnly bool, now time.Time) bool {
	if dateOnly {
		y, m, d := at.In(companyZone).Date()
		ny, nm, nd := now.In(companyZone).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).After(time.Date(ny, nm, nd, 0, 0, 0, 0, time.UTC))
	}
	return at.After(now)
}
