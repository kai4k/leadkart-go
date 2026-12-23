package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// ImportMemberRow is one row of a team import chunk (plan 2026-12-07), as the browser sends it.
type ImportMemberRow struct {
	FirstName string   `json:"first_name"`
	LastName  string   `json:"last_name"`
	Email     string   `json:"email"`
	RoleIDs   []string `json:"role_ids"`
	// ManagerEmail is the address of the member's manager: a row of this chunk, or a member of
	// the company; empty for none.
	ManagerEmail string `json:"manager_email,omitzero"`
	// ManagerInImport says the manager is a row of the same import in another chunk. A dry run
	// accepts an unknown manager address on its word; a commit ignores it (the manager's chunk
	// committed first, so the manager is a member by then, or the row fails).
	ManagerInImport bool `json:"manager_in_import,omitzero"`
	// Mobile is the member's optional mobile as typed (lane OW): stored in E.164, unique among the
	// company's current members and the chunk's rows.
	Mobile string `json:"mobile,omitzero"`
}

// ImportMembersCommand is one chunk of a team import into TenantID; Actor is built once by the
// port. The new members' creator is derived from Actor: the importing member, or none for
// LeadKart staff inside the operator scope.
type ImportMembersCommand struct {
	TenantID tenancy.ID
	Actor    authority.Actor
	Request  bulkimport.Request[ImportMemberRow]
	// CommandID is the request's X-Command-Id (zero when it named none). A commit requires one
	// (bulkimport.ErrCommandIDRequired); a refused commit names the chunk bulkimport.RefusalChunkID
	// derives from it, so a retried refusal counts once in the log.
	CommandID uuid.UUID
}

// ImportMembersResult is the verdict of every row of the chunk, in row order (with the new
// membership ids on a commit).
type ImportMembersResult struct {
	Results []bulkimport.RowResult
}

// ImportEventEnqueuer writes the chunk events no aggregate carries to the outbox, in the unit of
// work open in ctx (adapters.OutboxEnqueuer).
type ImportEventEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}

// The row fields of a team import, as the answer names them.
const (
	importFieldFirstName    = "first_name"
	importFieldLastName     = "last_name"
	importFieldEmail        = "email"
	importFieldRoleIDs      = "role_ids"
	importFieldManagerEmail = "manager_email"
	importFieldMobile       = "mobile"
)

// The team import's own row codes (the shared ones are bulkimport's) and its one warning.
const (
	ImportCodeAlreadyMember      = "already_member"
	ImportCodeUnknownRole        = "unknown_role"
	ImportCodeRoleNotAssignable  = "role_not_assignable"
	ImportCodeManagerNotFound    = "manager_not_found"
	ImportCodeManagerLeft        = "manager_left"
	ImportCodeManagerIsSelf      = "manager_is_self"
	ImportCodeManagerCycle       = "manager_cycle"
	ImportCodeManagerNotEligible = "manager_not_eligible"
	ImportCodeManagerRowInvalid  = "manager_row_invalid"
	// ImportCodeMobileTaken: another current member of the company holds the mobile (lane OW).
	ImportCodeMobileTaken = "mobile_taken"
	// ImportWarnMobileInvalid: the row's mobile is no Indian mobile number; the member lands without
	// one (a warning, not a failure: lane OW round 1).
	ImportWarnMobileInvalid = "mobile_invalid"
	// ImportCodeStaffEmail: the address is LeadKart staff's (a current member of the platform
	// tenant); a company never attaches it (owner decision 2026-12-08, [ErrStaffEmail]).
	ImportCodeStaffEmail = "staff_email"
)

// ImportMembersHandler imports one chunk of team members (plan 2026-12-07): every row is judged
// by the rules of one added member (a valid name and address, not already a member of the
// company in any status, roles of the company the actor may assign, a manager the actor may
// appoint with no cycle and no tree deeper than [hierarchy.MaxReportingDepth]); a manager row of
// the same chunk is created before its reports. A dry run answers the verdicts and writes
// nothing. A commit is all or nothing: every row passes and the chunk's persons, members (all
// Inactive, ADR 0079), reporting-line history and ONE MembersImportedV1 commit together, or
// nothing is written and the refusal is recorded (MemberImportRefusedV1). No argon2 work: an
// imported person has no credential until activation issues one.
//
// Lock order, inside one platform-scoped transaction: the tenant authority lock, then the
// chunk's existing persons FOR KEY SHARE (one statement, ordered by id), then the inserts (new
// persons in email order, then the members). Every other writer of the company's members holds
// the same tenant lock first; the key-share lock conflicts only with an email change (a key
// update) of those persons, never with the FOR NO KEY UPDATE every other person writer takes
// (sign-in, activation, the person change guard, one added member).
type ImportMembersHandler struct {
	uow             pg.UnitOfWork
	persons         person.Repository
	memberships     membership.Repository
	roles           role.Repository
	history         membership.ReportingHistory
	lock            AuthorityLocker
	events          ImportEventEnqueuer
	now             func() time.Time
	newPersonID     func() person.ID
	newMembershipID func() memberid.ID
	newChunkID      func() uuid.UUID
}

// NewImportMembersHandler wires the handler against interfaces only; every dependency is
// required (`now` is required).
func NewImportMembersHandler(uow pg.UnitOfWork, persons person.Repository, memberships membership.Repository, roles role.Repository,
	history membership.ReportingHistory, lock AuthorityLocker, events ImportEventEnqueuer,
	now func() time.Time, newPersonID func() person.ID, newMembershipID func() memberid.ID, newChunkID func() uuid.UUID,
) ImportMembersHandler {
	if uow == nil || persons == nil || memberships == nil || roles == nil || history == nil || lock == nil || events == nil {
		panic("command: NewImportMembersHandler all dependencies required")
	}
	if newPersonID == nil || newMembershipID == nil || newChunkID == nil {
		panic("command: NewImportMembersHandler id factories required")
	}
	if now == nil {
		panic("command: NewImportMembersHandler now required")
	}
	return ImportMembersHandler{uow: uow, persons: persons, memberships: memberships, roles: roles, history: history, lock: lock,
		events: events, now: now, newPersonID: newPersonID, newMembershipID: newMembershipID, newChunkID: newChunkID}
}

// Handle judges the chunk and, on a commit whose every row passes, writes it. The token's actor
// is asked first, then a commit's command id, before anything is read (the port spent the company's
// bulk budget). A dry run answers the results. A commit answers the results with the new membership ids,
// or bulkimport.ErrCommandIDRequired, a *bulkimport.RefusedError (some row failed),
// bulkimport.ErrConflict (the company changed under the commit), or
// an authority error; nothing is written then.
func (h ImportMembersHandler) Handle(ctx context.Context, cmd ImportMembersCommand) (ImportMembersResult, error) {
	if err := cmd.Actor.MayImportMembers(cmd.TenantID); err != nil {
		return ImportMembersResult{}, err
	}
	if !cmd.Request.DryRun && cmd.CommandID == uuid.Nil {
		return ImportMembersResult{}, fmt.Errorf("import members: %w", bulkimport.ErrCommandIDRequired)
	}
	now := h.now()
	chunk := h.newChunkID()
	v := bulkimport.NewVerdicts(len(cmd.Request.Rows))
	plans := planImportRows(cmd.Request.Rows, v)
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		actor, err := lockedAdder(ctx, h.lock, h.facts(), cmd.TenantID, cmd.Actor, now, authority.Actor.MayImportMembers)
		if err != nil {
			return err
		}
		known, err := h.load(ctx, cmd, plans)
		if err != nil {
			return err
		}
		d := importDecision{h: h, cmd: cmd, actor: actor, creator: creatorOf(cmd), known: known, plans: plans, v: v, now: now, chunk: chunk}
		if err := d.decide(); err != nil {
			return err
		}
		if cmd.Request.DryRun || !v.OK() {
			return nil
		}
		return d.write(ctx)
	})
	switch {
	case errors.Is(err, person.ErrEmailTaken), errors.Is(err, membership.ErrAlreadyMember), errors.Is(err, membership.ErrMobileTaken):
		if err := h.refuse(ctx, cmd, len(plans), now); err != nil {
			return ImportMembersResult{}, err
		}
		return ImportMembersResult{}, fmt.Errorf("import members: %w", bulkimport.ErrConflict)
	case err != nil:
		return ImportMembersResult{}, err
	case !cmd.Request.DryRun && !v.OK():
		if err := h.refuse(ctx, cmd, v.FailedCount(), now); err != nil {
			return ImportMembersResult{}, err
		}
		return ImportMembersResult{}, &bulkimport.RefusedError{Results: v.Results()}
	}
	return ImportMembersResult{Results: v.Results()}, nil
}

func (h ImportMembersHandler) facts() authorityFacts {
	return authorityFacts{memberships: h.memberships, roles: h.roles, persons: h.persons}
}

// refuse records a refused commit in a unit of work of its own (the chunk's was rolled back or
// wrote nothing). The refusal names the chunk derived from the commit's command id: a retry of the
// same command is refused again and must not count twice in the import log.
func (h ImportMembersHandler) refuse(ctx context.Context, cmd ImportMembersCommand, failed int, now time.Time) error {
	facts, tid, err := chunkFacts(cmd, uuid.Nil, now)
	if err != nil {
		return err
	}
	facts.ChunkID = bulkimport.RefusalChunkID(tid, cmd.Request.ImportID, cmd.CommandID)
	facts.Failed = failed
	ev := integrationevents.MemberImportRefusedV1{ChunkFacts: facts, TenantIDClaim: tid}
	if err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error { return h.events.EnqueueInTx(ctx, ev) }); err != nil {
		return fmt.Errorf("import members: record the refusal: %w", err)
	}
	return nil
}

// chunkFacts is what both chunk events carry, and the company's id on the wire.
func chunkFacts(cmd ImportMembersCommand, chunk uuid.UUID, now time.Time) (bulkimport.ChunkFacts, uuid.UUID, error) {
	tid, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return bulkimport.ChunkFacts{}, uuid.Nil, fmt.Errorf("import members: tenant id: %w", err)
	}
	f := bulkimport.ChunkFacts{ImportID: cmd.Request.ImportID, ChunkID: chunk, Kind: bulkimport.KindUsers,
		FileName: cmd.Request.FileName, LastChunk: cmd.Request.LastChunk, At: now.UTC()}
	if cmd.Actor.ActsAsMemberOf(cmd.TenantID) {
		if f.ActorMembershipID, err = uuid.Parse(cmd.Actor.MembershipID().String()); err != nil {
			return bulkimport.ChunkFacts{}, uuid.Nil, fmt.Errorf("import members: actor id: %w", err)
		}
	} else if pid := cmd.Actor.OperatorPersonID(); !pid.IsZero() {
		if f.OperatorPersonID, err = uuid.Parse(pid.String()); err != nil {
			return bulkimport.ChunkFacts{}, uuid.Nil, fmt.Errorf("import members: operator id: %w", err)
		}
	}
	return f, tid, nil
}

// creatorOf is the membership the new members record as their creator: the actor's own when they
// are a member of the company, none for LeadKart staff acting inside the operator scope (their
// membership is another company's).
func creatorOf(cmd ImportMembersCommand) memberid.ID {
	if cmd.Actor.ActsAsMemberOf(cmd.TenantID) {
		return cmd.Actor.MembershipID()
	}
	return ""
}

// importRowPlan is a row as the rules that need no read left it: trimmed names, the parsed
// address (zero when it failed), the parsed role ids (no id twice) and the manager's address
// (zero for none, or when it failed).
type importRowPlan struct {
	row         ImportMemberRow
	first, last string
	email       email.Address
	roleIDs     []role.ID
	manager     email.Address
	mobile      string // E.164; empty for none, or when it failed
}

// planImportRows applies every row rule that needs no read.
func planImportRows(rows []ImportMemberRow, v *bulkimport.Verdicts) []importRowPlan {
	plans := make([]importRowPlan, len(rows))
	seen := make(map[string]struct{}, len(rows))
	mobiles := make(map[string]struct{}, len(rows))
	for i, r := range rows {
		p := importRowPlan{row: r, first: strings.TrimSpace(r.FirstName), last: strings.TrimSpace(r.LastName)}
		if err := person.CheckName(importFieldFirstName, p.first); err != nil {
			v.Fail(i, importFieldFirstName, nameCode(err))
		}
		if err := person.CheckName(importFieldLastName, p.last); err != nil {
			v.Fail(i, importFieldLastName, nameCode(err))
		}
		p.email = planEmail(i, r.Email, seen, v)
		p.roleIDs = planRoles(i, r.RoleIDs, v)
		p.mobile = planMobile(i, r.Mobile, mobiles, v)
		if raw := strings.TrimSpace(r.ManagerEmail); raw != "" {
			m, err := email.New(raw)
			switch {
			case err != nil:
				v.Fail(i, importFieldManagerEmail, bulkimport.CodeInvalid)
			case !p.email.IsZero() && m.Equal(p.email):
				v.Fail(i, importFieldManagerEmail, ImportCodeManagerIsSelf)
			default:
				p.manager = m
			}
		}
		plans[i] = p
	}
	return plans
}

// nameCode is the row code of a refused name: required, too_long, or invalid.
func nameCode(err error) string {
	var he *humantext.Error
	if errors.As(err, &he) && (he.WireCode() == bulkimport.CodeRequired || he.WireCode() == bulkimport.CodeTooLong) {
		return he.WireCode()
	}
	return bulkimport.CodeInvalid
}

func planEmail(i int, raw string, seen map[string]struct{}, v *bulkimport.Verdicts) email.Address {
	if strings.TrimSpace(raw) == "" {
		v.Fail(i, importFieldEmail, bulkimport.CodeRequired)
		return email.Address{}
	}
	addr, err := email.New(raw)
	if err != nil {
		v.Fail(i, importFieldEmail, bulkimport.CodeInvalid)
		return email.Address{}
	}
	if _, dup := seen[addr.String()]; dup {
		v.Fail(i, importFieldEmail, bulkimport.CodeDuplicateInImport)
	}
	seen[addr.String()] = struct{}{}
	return addr
}

// planMobile reads the row's mobile: one an earlier row of the chunk gave fails the row. One that is no
// Indian mobile is optional data lost, not a failed row (lane OW round 1, review M-5): the member lands
// without it and the row warns [ImportWarnMobileInvalid].
func planMobile(i int, raw string, seen map[string]struct{}, v *bulkimport.Verdicts) string {
	mobile, err := membership.ParseMobile(raw)
	if err != nil {
		v.Warn(i, ImportWarnMobileInvalid)
		return ""
	}
	if mobile == "" {
		return ""
	}
	if _, dup := seen[mobile]; dup {
		v.Fail(i, importFieldMobile, bulkimport.CodeDuplicateInImport)
	}
	seen[mobile] = struct{}{}
	return mobile
}

func planRoles(i int, raw []string, v *bulkimport.Verdicts) []role.ID {
	if len(raw) == 0 {
		v.Fail(i, importFieldRoleIDs, bulkimport.CodeRequired)
		return nil
	}
	out := make([]role.ID, 0, len(raw))
	for _, s := range raw {
		id, err := role.ParseID(strings.TrimSpace(s))
		switch {
		case err != nil:
			v.Fail(i, importFieldRoleIDs, ImportCodeUnknownRole)
		case !slices.Contains(out, id):
			out = append(out, id)
		}
	}
	return out
}

// importKnown is what the chunk's rows are judged against, read once under the tenant lock.
type importKnown struct {
	persons map[string]*person.Person         // by email: every person a row or a manager names
	members map[string]*membership.Membership // by email: this company's members, any status
	roles   map[role.ID]*role.Role            // the company's roles, deleted ones included
	// depths: how many members sit above each existing member a row names as its manager.
	depths map[memberid.ID]int
	// current: the current memberships of the existing persons the rows would add.
	current map[person.ID][]membership.Ref
	// mobiles: the current members of the company holding a mobile a row gives.
	mobiles map[string]membership.MobileHolder
}

// load reads, in this order, the persons the chunk names (FOR KEY SHARE), this company's members
// among them, the depth of every existing member named as a manager (one read), the company's
// roles and the current memberships of the existing persons. Each is one set read whatever the
// chunk holds.
func (h ImportMembersHandler) load(ctx context.Context, cmd ImportMembersCommand, plans []importRowPlan) (importKnown, error) {
	var addrs []email.Address
	seen := make(map[string]struct{}, 2*len(plans))
	for _, p := range plans {
		for _, a := range []email.Address{p.email, p.manager} {
			if _, dup := seen[a.String()]; !a.IsZero() && !dup {
				seen[a.String()] = struct{}{}
				addrs = append(addrs, a)
			}
		}
	}
	k := importKnown{persons: map[string]*person.Person{}, members: map[string]*membership.Membership{}, roles: map[role.ID]*role.Role{}}
	persons, err := h.persons.GetManyByEmail(ctx, addrs)
	if err != nil {
		return importKnown{}, fmt.Errorf("import members: read persons: %w", err)
	}
	for _, p := range persons {
		k.persons[p.Email().String()] = p
	}
	members, err := h.memberships.ListByEmails(ctx, cmd.TenantID, addrs)
	if err != nil {
		return importKnown{}, fmt.Errorf("import members: read members: %w", err)
	}
	for _, m := range members {
		k.members[m.Email.String()] = m.Membership
	}
	if k.depths, err = h.memberships.GetDepths(ctx, cmd.TenantID, managersAmong(plans, k.members)); err != nil {
		return importKnown{}, fmt.Errorf("import members: read manager depths: %w", err)
	}
	roles, err := h.roles.ListByTenant(ctx, cmd.TenantID)
	if err != nil {
		return importKnown{}, fmt.Errorf("import members: read roles: %w", err)
	}
	for _, r := range roles {
		k.roles[r.ID()] = r
	}
	if k.mobiles, err = h.memberships.ListCurrentByMobiles(ctx, cmd.TenantID, mobilesOf(plans)); err != nil {
		return importKnown{}, fmt.Errorf("import members: read members by mobile: %w", err)
	}
	k.current, err = h.currentElsewhere(ctx, plans, k)
	return k, err
}

// mobilesOf is every mobile the rows give, once each.
func mobilesOf(plans []importRowPlan) []string {
	var out []string
	seen := make(map[string]struct{}, len(plans))
	for _, p := range plans {
		if _, dup := seen[p.mobile]; p.mobile != "" && !dup {
			seen[p.mobile] = struct{}{}
			out = append(out, p.mobile)
		}
	}
	return out
}

// managersAmong is every member of the company a row names as its manager, once each.
func managersAmong(plans []importRowPlan, members map[string]*membership.Membership) []memberid.ID {
	var out []memberid.ID
	seen := map[memberid.ID]struct{}{}
	for _, p := range plans {
		m := members[p.manager.String()]
		if p.manager.IsZero() || m == nil {
			continue
		}
		if _, dup := seen[m.ID()]; !dup {
			seen[m.ID()] = struct{}{}
			out = append(out, m.ID())
		}
	}
	return out
}

// currentElsewhere reads, for the existing persons the rows would add, their current memberships
// (one statement): a row of LeadKart staff fails, and a person who keeps their login is warned
// about (owner decision 2026-12-08).
func (h ImportMembersHandler) currentElsewhere(ctx context.Context, plans []importRowPlan, k importKnown) (map[person.ID][]membership.Ref, error) {
	var ids []person.ID
	for _, p := range plans {
		if existing, ok := k.persons[p.email.String()]; ok && !p.email.IsZero() && k.members[p.email.String()] == nil {
			ids = append(ids, existing.ID())
		}
	}
	if len(ids) == 0 {
		return map[person.ID][]membership.Ref{}, nil
	}
	current, err := h.memberships.ListCurrentRefsForPersons(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("import members: read the persons' companies: %w", err)
	}
	return current, nil
}

// placedRow is a row the decision accepted: the person (new or existing), the membership as it
// will be stored, its projection (for the rows it manages) and how many members sit above it.
type placedRow struct {
	person    *person.Person
	newPerson bool
	m         *membership.Membership
	member    authority.Member
	depth     int
}

// importDecision is one chunk's judgement inside the locked transaction.
type importDecision struct {
	h      ImportMembersHandler
	cmd    ImportMembersCommand
	actor  authority.Actor
	known  importKnown
	plans  []importRowPlan
	v      *bulkimport.Verdicts
	now    time.Time
	chunk  uuid.UUID
	placed []*placedRow
	// managers caches each existing manager's projection and depth (read once per manager).
	managers map[memberid.ID]existingManager
	// creator is the new members' creator: the importing member, zero for staff (creatorOf).
	creator memberid.ID
}

type existingManager struct {
	member authority.Member
	depth  int
	// active: the manager is Active, a fact the new member's registration carries (its manager is told
	// of the report from it). An Inactive manager (switched off, or imported Inactive by an earlier chunk of this import)
	// takes reports but cannot open the notice yet.
	active bool
	err    string // the row code every report of this manager gets; empty when eligible
}

// decide judges every row, managers before their reports. Every read is done (load): judging
// is pure.
func (d *importDecision) decide() error {
	inChunk := inChunkManagers(d.plans)
	order, cyclic := orderByManager(inChunk)
	d.placed = make([]*placedRow, len(d.plans))
	d.managers = map[memberid.ID]existingManager{}
	for _, i := range order {
		if err := d.row(i, inChunk[i], cyclic[i]); err != nil {
			return err
		}
	}
	return nil
}

// row judges row i (its in-chunk manager row, -1 for none) and places it when it passes.
func (d *importDecision) row(i, managerRow int, cyclic bool) error {
	p := d.plans[i]
	if !p.email.IsZero() && d.known.members[p.email.String()] != nil {
		d.v.Fail(i, importFieldEmail, ImportCodeAlreadyMember)
	}
	if _, held := d.known.mobiles[p.mobile]; p.mobile != "" && held {
		d.v.Fail(i, importFieldMobile, ImportCodeMobileTaken)
	}
	roles := d.rowRoles(i, p)
	existing := d.known.persons[p.email.String()]
	if p.email.IsZero() {
		existing = nil
	}
	// A dry run judges every person the company does not hold as a fresh one, so its verdicts
	// never tell whether an address belongs to a suspended or deactivated person (review I2);
	// the commit judges the real person.
	state := authority.NewPersonState(true, false)
	personID := d.h.newPersonID()
	if existing != nil {
		personID = existing.ID()
		if refuseStaff(d.cmd.TenantID, d.cmd.Actor.PlatformTenantID(), d.known.current[existing.ID()]) != nil {
			d.v.Fail(i, importFieldEmail, ImportCodeStaffEmail)
		}
		if !d.cmd.Request.DryRun {
			state = authority.NewPersonState(existing.IsActive(), existing.IsGloballySuspended())
		}
	}
	in := membership.ImportedMember{ID: d.h.newMembershipID(), PersonID: personID, TenantID: d.cmd.TenantID,
		CreatedBy: d.creator, ImportID: d.cmd.Request.ImportID.String(), Mobile: d.plans[i].mobile}
	sub, err := d.authoriseRoles(i, in, roles, state)
	if err != nil {
		return err
	}
	mgr, err := d.manager(i, managerRow, cyclic, sub)
	if err != nil || d.v.Failed(i) {
		return err
	}
	return d.place(i, in, roles, mgr, existing, state)
}

// rowRoles are the company's roles the row names; an id the company does not have fails the row.
func (d *importDecision) rowRoles(i int, p importRowPlan) []*role.Role {
	out := make([]*role.Role, 0, len(p.roleIDs))
	for _, id := range p.roleIDs {
		r, ok := d.known.roles[id]
		if !ok {
			d.v.Fail(i, importFieldRoleIDs, ImportCodeUnknownRole)
			continue
		}
		out = append(out, r)
	}
	return out
}

// authoriseRoles asks whether the actor may give the new member each of its roles, decided as
// assignments to the member before it holds any (each role below the actor and within their
// ceiling), and answers the member's projection with its roles (the manager rule's subordinate).
func (d *importDecision) authoriseRoles(i int, in membership.ImportedMember, roles []*role.Role, state authority.PersonState) (authority.Member, error) {
	bare, err := membership.NewImported(in, d.now)
	if err != nil {
		return authority.Member{}, fmt.Errorf("import members: row %d: %w", i, err)
	}
	target, err := authority.MemberOf(bare, nil, d.now, state)
	if err != nil {
		return authority.Member{}, fmt.Errorf("import members: row %d: %w", i, err)
	}
	for _, r := range roles {
		if err := d.actor.MayAssignRole(target, r); err != nil {
			d.v.Fail(i, importFieldRoleIDs, ImportCodeRoleNotAssignable)
		}
	}
	in.RoleIDs = roleIDsOf(roles)
	withRoles, err := membership.NewImported(in, d.now)
	if err != nil {
		return authority.Member{}, fmt.Errorf("import members: row %d: %w", i, err)
	}
	sub, err := authority.MemberOf(withRoles, roles, d.now, state)
	if err != nil {
		return authority.Member{}, fmt.Errorf("import members: row %d: %w", i, err)
	}
	return sub, nil
}

func roleIDsOf(roles []*role.Role) []role.ID {
	out := make([]role.ID, 0, len(roles))
	for _, r := range roles {
		out = append(out, r.ID())
	}
	return out
}

// rowManager is the manager decided for a row: none (zero id), a row of this chunk, or an
// existing member.
type rowManager struct {
	id    memberid.ID
	depth int // members above the row
	// active: an existing Active member (a manager created in this chunk starts Inactive): the
	// fact the new member's registration carries.
	active bool
}

// manager decides row i's manager and fails the row when it is not eligible.
func (d *importDecision) manager(i, managerRow int, cyclic bool, sub authority.Member) (rowManager, error) {
	p := d.plans[i]
	var mgr authority.Member
	var out rowManager
	switch {
	case p.manager.IsZero():
		return rowManager{}, nil
	case cyclic:
		d.v.Fail(i, importFieldManagerEmail, ImportCodeManagerCycle)
		return rowManager{}, nil
	case managerRow >= 0:
		above := d.placed[managerRow]
		if above == nil {
			d.v.Fail(i, importFieldManagerEmail, ImportCodeManagerRowInvalid)
			return rowManager{}, nil
		}
		mgr, out = above.member, rowManager{id: above.m.ID(), depth: above.depth + 1}
	case d.known.members[p.manager.String()] != nil:
		em, err := d.existingManager(p.manager)
		if err != nil {
			return rowManager{}, err
		}
		if em.err != "" {
			d.v.Fail(i, importFieldManagerEmail, em.err)
			return rowManager{}, nil
		}
		mgr, out = em.member, rowManager{id: em.member.ID(), depth: em.depth + 1, active: em.active}
	case d.cmd.Request.DryRun && p.row.ManagerInImport:
		return rowManager{}, nil
	default:
		d.v.Fail(i, importFieldManagerEmail, ImportCodeManagerNotFound)
		return rowManager{}, nil
	}
	if out.depth > hierarchy.MaxReportingDepth || d.actor.MayReplaceManager(sub, mgr, nil) != nil {
		d.v.Fail(i, importFieldManagerEmail, ImportCodeManagerNotEligible)
		return rowManager{}, nil
	}
	return out, nil
}

// existingManager projects the company's member holding addr, once per manager however many rows
// name them.
func (d *importDecision) existingManager(addr email.Address) (existingManager, error) {
	m := d.known.members[addr.String()]
	if em, ok := d.managers[m.ID()]; ok {
		return em, nil
	}
	em, err := d.projectManager(m, d.known.persons[addr.String()])
	if err != nil {
		return existingManager{}, err
	}
	d.managers[m.ID()] = em
	return em, nil
}

func (d *importDecision) projectManager(m *membership.Membership, p *person.Person) (existingManager, error) {
	if m.Status() == membership.StatusLeft {
		return existingManager{err: ImportCodeManagerLeft}, nil
	}
	if p == nil {
		return existingManager{err: ImportCodeManagerNotFound}, nil
	}
	roles := make([]*role.Role, 0, len(m.RoleAssignments()))
	for _, id := range m.RoleAssignments() {
		if r, ok := d.known.roles[id]; ok {
			roles = append(roles, r)
		}
	}
	member, _, err := memberFrom(m, roles, p, d.now)
	if err != nil {
		return existingManager{err: ImportCodeManagerNotEligible}, nil // an inconsistent manager is a row verdict
	}
	depth, ok := d.known.depths[m.ID()]
	switch {
	case !ok:
		return existingManager{}, fmt.Errorf("import members: no depth read for manager %s", m.ID())
	case depth >= hierarchy.MaxReportingDepth: // as depthAbove: no room for a report under them
		return existingManager{err: ImportCodeManagerNotEligible}, nil
	}
	return existingManager{member: member, depth: depth, active: m.Status() == membership.StatusActive}, nil
}

// place builds what a passing row writes: the membership with its roles and manager, and the
// person when it is new. An existing person joins with their names; their login in this company is
// issued at activation, like a new person's (ADR 0079 amendment, goal 7).
func (d *importDecision) place(i int, in membership.ImportedMember, roles []*role.Role, mgr rowManager, existing *person.Person, state authority.PersonState) error {
	p := d.plans[i]
	in.RoleIDs, in.ReportsTo, in.ReportsToActive = roleIDsOf(roles), mgr.id, mgr.active
	m, err := membership.NewImported(in, d.now)
	if err != nil {
		return fmt.Errorf("import members: row %d: %w", i, err)
	}
	member, err := authority.MemberOf(m, roles, d.now, state)
	if err != nil {
		return fmt.Errorf("import members: row %d: %w", i, err)
	}
	row := &placedRow{person: existing, m: m, member: member, depth: mgr.depth}
	if existing == nil {
		if row.person, err = person.NewAwaitingActivation(in.PersonID, p.email, p.first, p.last, d.now); err != nil {
			return fmt.Errorf("import members: row %d: %w", i, err)
		}
		row.newPerson = true
	}
	d.placed[i] = row
	return nil
}

// write stores the chunk: the new persons (in email order, the one insert order of every
// import), the members (whose Registered events drain as one members_registered event), their first
// reporting-line rows, and one MembersImportedV1 (the chunk's facts).
func (d *importDecision) write(ctx context.Context) error {
	var persons []*person.Person
	var members []*membership.Membership
	var changes []membership.ReportingChange
	created := 0
	for i, row := range d.placed {
		if row.newPerson {
			persons = append(persons, row.person)
		}
		members = append(members, row.m)
		if mgr := row.m.ReportsTo(); !mgr.IsZero() {
			changes = append(changes, reportingChange(d.actor, d.cmd.TenantID, row.m.ID(), "", mgr, "", d.chunk.String(), d.now))
		}
		created++
		d.v.Created(i, row.m.ID().String())
	}
	slices.SortFunc(persons, func(a, b *person.Person) int { return strings.Compare(a.Email().String(), b.Email().String()) })
	if len(persons) > 0 {
		if err := d.h.persons.AddMany(ctx, persons); err != nil {
			return fmt.Errorf("import members: add persons: %w", err)
		}
	}
	if err := d.h.memberships.AddMany(ctx, d.cmd.TenantID, members); err != nil {
		return fmt.Errorf("import members: add members: %w", err)
	}
	if err := newReportingLog("ImportMembersHandler", d.h.history).record(ctx, changes...); err != nil {
		return err
	}
	return d.enqueueImported(ctx, created)
}

func (d *importDecision) enqueueImported(ctx context.Context, created int) error {
	facts, tid, err := chunkFacts(d.cmd, d.chunk, d.now)
	if err != nil {
		return err
	}
	facts.Created = created
	if err := d.h.events.EnqueueInTx(ctx, integrationevents.MembersImportedV1{ChunkFacts: facts, TenantIDClaim: tid}); err != nil {
		return fmt.Errorf("import members: enqueue: %w", err)
	}
	return nil
}
