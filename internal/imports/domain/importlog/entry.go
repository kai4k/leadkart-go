// Package importlog owns the [Entry] aggregate: one line per bulk import of a company (plan
// 2026-12-07, ADR 0080), whatever it created (suppliers, products, batches, team members, leads,
// customer accounts, opening bills). The line is fed only by the chunk events of the module that owns
// each kind: a committed chunk adds what it created (and, for a per-row kind, the to-fix rows it held
// in the Import inbox, ADR 0081), a refused chunk adds the rows that failed and stops the import, the
// last committed chunk finishes it, a retry from the inbox moves its rows out of failed. Nothing here
// writes or judges the imported records.
//
// The line is never deleted (ADR 0071); it only grows as chunks arrive. Each chunk counts once: the
// [ChunkLedger] keeps the id of every chunk recorded, and events arrive at least once.
package importlog

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is returned for an entry or a chunk that breaks an invariant (a malformed event).
var ErrInvalid = errors.New("importlog: invalid")

// MaxFileNameRunes bounds the file name; it is the bulk-import contract's bound
// (bulkimport.MaxFileNameRunes, pinned equal by a test in app/command) and the CHECK of
// imports.import_log.
const MaxFileNameRunes = 255

// StaleAfter is how long a running import may stay without a chunk before it reads [StatusStopped]:
// the tab that drove it was closed or lost its connection, and nothing will finish it.
const StaleAfter = 30 * time.Minute

// ID is the import's id (UUID), minted once per import by the browser.
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// IsZero reports whether the ID is unset.
func (i ID) IsZero() bool { return i == "" }

// Status is where an import stands.
type Status string

// The closed set of statuses (the CHECK of imports.import_log).
const (
	StatusRunning Status = "running"
	StatusDone    Status = "done"
	StatusStopped Status = "stopped"
)

// IsValid reports whether s is in the closed set.
func (s Status) IsValid() bool {
	return s == StatusRunning || s == StatusDone || s == StatusStopped
}

// Actor is who ran the import: a member of the company, or LeadKart staff inside the company's
// operator scope (exactly one of the two, or neither for an actor the event could not name).
type Actor struct {
	MembershipID     membership.ID
	OperatorPersonID PersonID
}

// CheckAuthor is [completeness.CheckAuthor] of the actor: exactly one of a member or an operator
// person, each a UUID, else [completeness.ErrAuthor]. An Import inbox row and a claimed source key
// require it of their author (ADR 0081); the log itself also takes an actor an event could not name.
func (a Actor) CheckAuthor() error {
	operator := uuid.Nil
	if !a.OperatorPersonID.IsZero() {
		id, err := uuid.Parse(a.OperatorPersonID.String())
		if err != nil {
			return fmt.Errorf("%w: operator %q is not a uuid", completeness.ErrAuthor, a.OperatorPersonID)
		}
		operator = id
	}
	return completeness.CheckAuthor(a.MembershipID.String(), operator)
}

// PersonID is a LeadKart staff person's id (UUID).
type PersonID string

// String returns the UUID string.
func (i PersonID) String() string { return string(i) }

// IsZero reports whether the ID is unset.
func (i PersonID) IsZero() bool { return i == "" }

// Chunk is one chunk's outcome as the log records it: committed (it created Created records; a
// per-row kind's commit also held Failed to-fix rows in the Import inbox, ADR 0081), refused whole
// (Failed rows did not pass; nothing was written), or a retry from the Import inbox (its Created and
// AlreadyThere rows left the inbox).
type Chunk struct {
	// ID tells the chunks apart; a chunk already in the ledger is not recorded again.
	ID        string
	Committed bool
	// Created counts the created records, the incomplete ones included.
	Created int
	// Incomplete is how many of Created are incomplete.
	Incomplete int
	// AlreadyThere is how many rows were already there.
	AlreadyThere int
	Failed       int
	// Retry marks a retry from the Import inbox (committed, Failed 0).
	Retry bool
	// Last marks the import's final chunk.
	Last bool
	// At is when the chunk committed or was refused.
	At time.Time
}

// Validate checks the chunk's own invariants: an id, a time, counts that are not negative, no more
// incomplete than created, a refused chunk that created nothing, and a retry that is committed and
// failed nothing (a retried row that is still to fix stays the row it was).
func (c Chunk) Validate() error {
	switch {
	case strings.TrimSpace(c.ID) == "":
		return fmt.Errorf("%w: chunk id required", ErrInvalid)
	case c.At.IsZero():
		return fmt.Errorf("%w: chunk time required", ErrInvalid)
	case c.Created < 0 || c.Failed < 0 || c.Incomplete < 0 || c.AlreadyThere < 0:
		return fmt.Errorf("%w: negative chunk counts", ErrInvalid)
	case c.Incomplete > c.Created:
		return fmt.Errorf("%w: more incomplete than created", ErrInvalid)
	case !c.Committed && (c.Created != 0 || c.AlreadyThere != 0):
		return fmt.Errorf("%w: a refused chunk created nothing", ErrInvalid)
	case c.Retry && (!c.Committed || c.Failed != 0):
		return fmt.Errorf("%w: a retry is committed and fails no row", ErrInvalid)
	}
	return nil
}

// Entry is one import's line in the log.
type Entry struct {
	id        ID
	tenantID  tenant.ID
	kind      string
	fileName  string
	actor     Actor
	startedAt time.Time
	updatedAt time.Time
	created   int
	failed    int
	status    Status
}

// New opens the line of an import with the first chunk that arrived. kind is the bulk-import kind
// (the app layer parses it against the closed list; imports.import_log's CHECK holds the same list).
func New(tenantID tenant.ID, id ID, kind, fileName string, actor Actor, first Chunk) (*Entry, error) {
	switch {
	case tenantID.IsZero():
		return nil, fmt.Errorf("%w: tenant required", ErrInvalid)
	case id.IsZero():
		return nil, fmt.Errorf("%w: import id required", ErrInvalid)
	case strings.TrimSpace(kind) == "":
		return nil, fmt.Errorf("%w: kind required", ErrInvalid)
	case strings.TrimSpace(fileName) == "":
		return nil, fmt.Errorf("%w: file name required", ErrInvalid)
	case utf8.RuneCountInString(fileName) > MaxFileNameRunes:
		return nil, fmt.Errorf("%w: file name longer than %d characters", ErrInvalid, MaxFileNameRunes)
	case !actor.MembershipID.IsZero() && !actor.OperatorPersonID.IsZero():
		return nil, fmt.Errorf("%w: an import has one actor", ErrInvalid)
	}
	if err := first.Validate(); err != nil {
		return nil, err
	}
	e := &Entry{id: id, tenantID: tenantID, kind: kind, fileName: fileName, actor: actor,
		startedAt: first.At.UTC(), updatedAt: first.At.UTC()}
	if first.Retry {
		// The retry arrived before its import's chunks: it only follows a commit, so the line opens
		// done; the import's own (older) chunks add their counts as they arrive.
		e.count(first)
		e.status = StatusDone
		return e, nil
	}
	e.apply(first)
	return e, nil
}

// UnmarshalFromDB rehydrates a stored entry. It does not validate.
func UnmarshalFromDB(tenantID tenant.ID, id ID, kind, fileName string, actor Actor, startedAt, updatedAt time.Time,
	created, failed int, status Status,
) *Entry {
	return &Entry{id: id, tenantID: tenantID, kind: kind, fileName: fileName, actor: actor,
		startedAt: startedAt, updatedAt: updatedAt, created: created, failed: failed, status: status}
}

// Record adds a chunk that is not yet on the line (the caller's ledger answers that). Its counts
// always add. The status follows the NEWEST chunk only: events arrive in no promised order, so a
// chunk older than the newest one recorded never moves the status back (a late commit cannot reopen
// a stopped or finished import). A committed chunk runs the import (a commit after a refusal is
// "Re-check and continue"), the last one finishes it, a refused one stops it. A retry from the inbox
// only moves counts: never the status, the start or the newest chunk's time.
func (e *Entry) Record(c Chunk) {
	if c.Retry {
		e.count(c)
		return
	}
	at := c.At.UTC()
	if at.Before(e.startedAt) {
		e.startedAt = at
	}
	if at.Before(e.updatedAt) {
		e.count(c)
		return
	}
	e.updatedAt = at
	e.apply(c)
}

func (e *Entry) apply(c Chunk) {
	e.count(c)
	switch {
	case !c.Committed:
		e.status = StatusStopped
	case c.Last:
		e.status = StatusDone
	default:
		e.status = StatusRunning
	}
}

// count adds a chunk's counts: created from a commit or a retry; failed from a refusal or a
// per-row commit's to-fix rows. A retry's created and already-there rows left the inbox, so they
// leave failed, which never goes below zero (a retry is recorded after the chunk that held its
// row in every real order; were it not, the line overcounts rather than reads negative).
func (e *Entry) count(c Chunk) {
	if c.Committed {
		e.created += c.Created
	}
	if c.Retry {
		e.failed = max(0, e.failed-c.Created-c.AlreadyThere)
		return
	}
	e.failed += c.Failed
}

// StatusAt is the status a reader sees at now: a running import idle longer than [StaleAfter] reads
// stopped (nothing will finish it), whatever is stored.
func (e *Entry) StatusAt(now time.Time) Status {
	if e.status == StatusRunning && now.Sub(e.updatedAt) > StaleAfter {
		return StatusStopped
	}
	return e.status
}

// ID returns the import id.
func (e *Entry) ID() ID { return e.id }

// TenantID returns the company the import ran in.
func (e *Entry) TenantID() tenant.ID { return e.tenantID }

// Kind returns what the import creates.
func (e *Entry) Kind() string { return e.kind }

// FileName returns the name of the file the rows came from.
func (e *Entry) FileName() string { return e.fileName }

// Actor returns who ran the import (from its first recorded chunk).
func (e *Entry) Actor() Actor { return e.actor }

// StartedAt returns the time of the earliest chunk recorded.
func (e *Entry) StartedAt() time.Time { return e.startedAt }

// UpdatedAt returns the time of the newest chunk recorded.
func (e *Entry) UpdatedAt() time.Time { return e.updatedAt }

// Created returns how many records the committed chunks created.
func (e *Entry) Created() int { return e.created }

// Failed returns how many rows failed: the refused chunks' rows and the to-fix rows the per-row
// commits held in the inbox, less those that left it on a retry.
func (e *Entry) Failed() int { return e.failed }

// Status returns the stored status (see [Entry.StatusAt] for what a reader sees).
func (e *Entry) Status() Status { return e.status }
