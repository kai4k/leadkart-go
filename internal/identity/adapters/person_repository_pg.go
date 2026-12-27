package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
)

// PersonRepository is the pgx/sqlc-backed [person.Repository]. Person is
// a global aggregate (non-RLS); writes run under platform scope to satisfy
// the outbox INSERT policy.
type PersonRepository struct {
	pool   *pgxpool.Pool
	tx     *pg.Transactor
	q      *db.Queries
	stamps person.StampEvictor

	// evict is the telemetry of a failed stamp eviction (see [evictTelemetry]).
	evict evictTelemetry
}

// evictWarnEvery is the minimum gap between two WARN lines about failed stamp
// evictions: a cache that is down fails every password change, and one line per
// failure would bury the log.
const evictWarnEvery = 30 * time.Second

// evictTelemetry reports a failed stamp eviction: the counter
// leadkart.identity.stamp_evict_failures on every failure and a WARN at most every
// [evictWarnEvery]. A failed eviction is not an error for the writer (the commit
// happened; the cached stamp expires within its 30 s TTL), but it IS the moment a
// changed password stops being "dead on every instance at once", so it must be visible.
type evictTelemetry struct {
	log      *slog.Logger
	failures metric.Int64Counter
	lastWarn atomic.Int64
}

// report counts the failure and logs it unless a line was logged recently.
func (t *evictTelemetry) report(ctx context.Context, id person.ID, err error, now time.Time) {
	if t.failures != nil {
		t.failures.Add(ctx, 1)
	}
	prev := t.lastWarn.Load()
	if now.UnixNano()-prev < int64(evictWarnEvery) || !t.lastWarn.CompareAndSwap(prev, now.UnixNano()) {
		return
	}
	if t.log == nil {
		return // the counter above is the signal when no logger was wired (tests)
	}
	t.log.WarnContext(ctx, "security-stamp cache eviction failed: the person's old access tokens stay valid until the cached stamp expires (at most 30 s); is the cache reachable?",
		"person_id", id.String(), "err", err)
}

// WithEvictionTelemetry sets the logger the failed evictions are logged to and the
// meter that counts them (default: no log line, the global meter provider). The host
// wires both.
func (r *PersonRepository) WithEvictionTelemetry(log *slog.Logger, meter metric.Meter) *PersonRepository {
	r.evict.log = log
	if meter != nil {
		r.evict.failures = newEvictCounter(meter)
	}
	return r
}

func newEvictCounter(meter metric.Meter) metric.Int64Counter {
	c, err := meter.Int64Counter("leadkart.identity.stamp_evict_failures",
		metric.WithDescription("Security-stamp cache evictions that failed after a committed stamp rotation."))
	if err != nil {
		return nil
	}
	return c
}

// WithStampEvictor makes every committed write that rotates a person's security
// stamp evict the cached stamp synchronously, right after the commit, in this
// process (see [PersonRepository.UpdateByID]). Optional: the outbox subscriber
// that does the same from the worker stays as the backstop.
func (r *PersonRepository) WithStampEvictor(e person.StampEvictor) *PersonRepository {
	r.stamps = e
	return r
}

// evictStampOnCommit schedules the eviction for after the surrounding transaction
// commits (never before: a read in between would refill the cache with the old
// stamp). Best-effort — the TTL and the subscriber bound a failure.
func (r *PersonRepository) evictStampOnCommit(ctx context.Context, id person.ID) {
	if r.stamps == nil {
		return
	}
	pg.OnCommit(ctx, func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := r.stamps.Invalidate(ctx, id); err != nil {
			r.evict.report(ctx, id, err, time.Now())
		}
	})
}

// NewPersonRepository wires the repository against a pool + transactor.
func NewPersonRepository(pool *pgxpool.Pool, tx *pg.Transactor) *PersonRepository {
	r := &PersonRepository{pool: pool, tx: tx, q: db.New(pool)}
	r.evict.failures = newEvictCounter(otel.Meter("leadkart/identity"))
	return r
}

// Add satisfies [person.Repository]. Joins an ambient UoW tx when present;
// otherwise opens a platform-scoped tx. Drains CreatedEvent into the outbox.
func (r *PersonRepository) Add(ctx context.Context, p *person.Person) error {
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return r.addOnTx(ctx, tx, p)
	})
}

// addOnTx inserts the person row and drains events. Unexported.
func (r *PersonRepository) addOnTx(ctx context.Context, tx pgx.Tx, p *person.Person) error {
	q := r.q.WithTx(tx)
	if err := insertPersonRow(ctx, q, p); err != nil {
		return err
	}
	return drainPersonEvents(ctx, tx, p)
}

// AddMany satisfies [person.Repository]: every person of the batch in ONE multi-row
// statement (INSERT ... SELECT FROM unnest; see sql/persons.sql), then their events, in the
// ambient unit of work or a platform-scoped transaction of its own. A unique violation (an
// email already held, or twice in the batch) is [person.ErrEmailTaken] and the statement
// writes nothing.
func (r *PersonRepository) AddMany(ctx context.Context, ps []*person.Person) error {
	if len(ps) == 0 {
		return nil
	}
	params, err := insertPersonsParams(ps)
	if err != nil {
		return err
	}
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.q.WithTx(tx).InsertPersons(ctx, params); err != nil {
			if isUniqueViolation(err) {
				return person.ErrEmailTaken
			}
			return fmt.Errorf("person repo: insert many: %w", err)
		}
		for _, p := range ps {
			if err := drainPersonEvents(ctx, tx, p); err != nil {
				return err
			}
		}
		return nil
	})
}

// insertPersonsParams is the column arrays of [PersonRepository.AddMany], one element per
// person, in order.
func insertPersonsParams(ps []*person.Person) (db.InsertPersonsParams, error) {
	n := len(ps)
	out := db.InsertPersonsParams{
		Ids: make([]pgtype.UUID, 0, n), Emails: make([]string, 0, n), FirstNames: make([]string, 0, n),
		LastNames: make([]string, 0, n), IsActives: make([]bool, 0, n), CreatedAts: make([]pgtype.Timestamptz, 0, n),
	}
	for _, p := range ps {
		uid, err := parsePersonID(p.ID())
		if err != nil {
			return db.InsertPersonsParams{}, err
		}
		out.Ids = append(out.Ids, pgconv.PgUUID(uid))
		out.Emails = append(out.Emails, p.Email().String())
		out.FirstNames = append(out.FirstNames, p.FirstName())
		out.LastNames = append(out.LastNames, p.LastName())
		out.IsActives = append(out.IsActives, p.IsActive())
		out.CreatedAts = append(out.CreatedAts, pgconv.PgRequiredTimestamp(p.CreatedAt()))
	}
	return out, nil
}

// runInTx joins an ambient UoW tx when present, else opens a platform-scoped
// tx (ADR 0067 Phase-4 UoW-join contract).
func (r *PersonRepository) runInTx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return fn(ctx, tx)
	}
	return r.tx.WithinTxPgx(ctx, pg.TxScopePlatform, fn)
}

// UpdateByID satisfies [person.Repository]. TDL UpdateFn pattern.
func (r *PersonRepository) UpdateByID(
	ctx context.Context,
	id person.ID,
	updateFn func(*person.Person) (bool, error),
) error {
	return r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		p, err := loadPersonForUpdate(ctx, q, id)
		if err != nil {
			return err
		}
		maySignInBefore, sessionsBefore := p.MaySignIn(), p.Sessions()
		shouldPersist, err := updateFn(p)
		if err != nil {
			return err
		}
		if !shouldPersist {
			return nil
		}
		if err := persistPerson(ctx, q, p); err != nil {
			return err
		}
		// The cached guard holds both: a person who may no longer sign in (its stamp reads
		// empty) or a new or ended session (one device per login) must reach every API
		// instance at once.
		if p.MaySignIn() != maySignInBefore || !maps.Equal(p.Sessions(), sessionsBefore) {
			r.evictStampOnCommit(ctx, id)
		}
		return drainPersonEvents(ctx, tx, p)
	})
}

// reader returns the queries bound to the ambient UoW tx when there is one
// (reads then see the same snapshot as the caller's other facts, ADR 0069),
// else the pool.
func (r *PersonRepository) reader(ctx context.Context) *db.Queries {
	if tx, ok := pg.TxFromContext(ctx); ok {
		return r.q.WithTx(tx)
	}
	return r.q
}

// GetByID satisfies [person.Repository]. Read-only.
func (r *PersonRepository) GetByID(ctx context.Context, id person.ID) (*person.Person, error) {
	return loadPerson(ctx, r.reader(ctx), id)
}

// GetByIDs satisfies [person.Repository]. Batched via WHERE id = ANY($1);
// avoids N round-trips.
func (r *PersonRepository) GetByIDs(ctx context.Context, ids []person.ID) (map[person.ID]*person.Person, error) {
	if len(ids) == 0 {
		return map[person.ID]*person.Person{}, nil
	}
	uids := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		u, err := parsePersonID(id)
		if err != nil {
			return nil, err
		}
		uids = append(uids, pgconv.PgUUID(u))
	}
	rows, err := r.reader(ctx).GetPersonsByIDs(ctx, uids)
	if err != nil {
		return nil, fmt.Errorf("person repo: get by ids: %w", err)
	}
	out := make(map[person.ID]*person.Person, len(ids))
	for _, row := range rows {
		p, err := rowToPerson(row)
		if err != nil {
			return nil, err
		}
		out[p.ID()] = p
	}
	return out, nil
}

// GetByIDForShare satisfies [person.Repository]: the read takes a SHARE lock, so
// it belongs inside the unit of work whose lifetime the lock should cover.
func (r *PersonRepository) GetByIDForShare(ctx context.Context, id person.ID) (*person.Person, error) {
	uid, err := parsePersonID(id)
	if err != nil {
		return nil, err
	}
	row, err := r.reader(ctx).GetPersonByIDForShare(ctx, pgconv.PgUUID(uid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, person.ErrNotFound
		}
		return nil, fmt.Errorf("person repo: get by id for share: %w", err)
	}
	return rowToPerson(row)
}

// GetByIDForKeyShare satisfies [person.Repository].
func (r *PersonRepository) GetByIDForKeyShare(ctx context.Context, id person.ID) (*person.Person, error) {
	uid, err := parsePersonID(id)
	if err != nil {
		return nil, err
	}
	if _, ok := pg.TxFromContext(ctx); !ok {
		return nil, errors.New("person repo: get by id for key share: requires an ambient UnitOfWork transaction")
	}
	row, err := r.reader(ctx).GetPersonByIDForKeyShare(ctx, pgconv.PgUUID(uid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, person.ErrNotFound
		}
		return nil, fmt.Errorf("person repo: get by id for key share: %w", err)
	}
	return rowToPerson(row)
}

// GetByIDExclusive satisfies [person.Repository].
func (r *PersonRepository) GetByIDExclusive(ctx context.Context, id person.ID) (*person.Person, error) {
	uid, err := parsePersonID(id)
	if err != nil {
		return nil, err
	}
	if _, ok := pg.TxFromContext(ctx); !ok {
		return nil, errors.New("person repo: get by id exclusive: requires an ambient UnitOfWork transaction")
	}
	row, err := r.reader(ctx).GetPersonByIDExclusive(ctx, pgconv.PgUUID(uid))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, person.ErrNotFound
		}
		return nil, fmt.Errorf("person repo: get by id exclusive: %w", err)
	}
	return rowToPerson(row)
}

// GetByEmail satisfies [person.Repository]. Looks up by globally-unique email, on the ambient
// transaction when there is one (a guarded email change holds the tenant lock and the person row
// while it asks; a second pooled connection could wait on them).
func (r *PersonRepository) GetByEmail(ctx context.Context, e email.Address) (*person.Person, error) {
	row, err := r.reader(ctx).GetPersonByEmail(ctx, e.String())
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, person.ErrNotFound
		}
		return nil, fmt.Errorf("person repo: get by email: %w", err)
	}
	return rowToPerson(row)
}

// GetManyByEmail satisfies [person.Repository]: one statement for every address, read FOR KEY
// SHARE in id order (on the ambient unit of work the rows stay locked until it ends; outside one
// the lock lasts the statement).
func (r *PersonRepository) GetManyByEmail(ctx context.Context, es []email.Address) ([]*person.Person, error) {
	if len(es) == 0 {
		return nil, nil
	}
	addrs := make([]string, 0, len(es))
	for _, e := range es {
		addrs = append(addrs, e.String())
	}
	rows, err := r.reader(ctx).GetPersonsByEmailsForKeyShare(ctx, addrs)
	if err != nil {
		return nil, fmt.Errorf("person repo: get many by email: %w", err)
	}
	out := make([]*person.Person, 0, len(rows))
	for _, row := range rows {
		p, err := rowToPerson(row)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// ----- Helpers ---------------------------------------------------------------

// loadPerson reads the person without locking it (read paths).
func loadPerson(ctx context.Context, q *db.Queries, id person.ID) (*person.Person, error) {
	return loadPersonWith(ctx, q, id, false)
}

// loadPersonForUpdate reads the person under the row lock (writers: UpdateByID),
// so every writer of one person serialises and persists a snapshot read after
// the previous writer committed.
func loadPersonForUpdate(ctx context.Context, q *db.Queries, id person.ID) (*person.Person, error) {
	return loadPersonWith(ctx, q, id, true)
}

func loadPersonWith(ctx context.Context, q *db.Queries, id person.ID, forUpdate bool) (*person.Person, error) {
	uid, err := parsePersonID(id)
	if err != nil {
		return nil, err
	}
	var row db.IdentityPerson
	if forUpdate {
		row, err = q.GetPersonByIDForUpdate(ctx, pgconv.PgUUID(uid))
	} else {
		row, err = q.GetPersonByID(ctx, pgconv.PgUUID(uid))
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, person.ErrNotFound
		}
		return nil, fmt.Errorf("person repo: get by id: %w", err)
	}
	return rowToPerson(row)
}

func insertPersonRow(ctx context.Context, q *db.Queries, p *person.Person) error {
	uid, err := parsePersonID(p.ID())
	if err != nil {
		return err
	}
	params := db.InsertPersonParams{
		ID:                     pgconv.PgUUID(uid),
		Email:                  p.Email().String(),
		FirstName:              p.FirstName(),
		LastName:               p.LastName(),
		IsActive:               p.IsActive(),
		CreatedAt:              pgconv.PgRequiredTimestamp(p.CreatedAt()),
		IsGloballySuspended:    p.IsGloballySuspended(),
		GlobalSuspensionReason: p.GlobalSuspensionReason(),
		GloballySuspendedAt:    pgconv.PgTimestamp(p.GloballySuspendedAt()),
	}
	if params.CurrentSessions, err = sessionsToPg(p.Sessions()); err != nil {
		return err
	}
	if err := q.InsertPerson(ctx, params); err != nil {
		if isUniqueViolation(err) {
			return person.ErrEmailTaken
		}
		return fmt.Errorf("person repo: insert: %w", err)
	}
	return nil
}

func persistPerson(ctx context.Context, q *db.Queries, p *person.Person) error {
	uid, err := parsePersonID(p.ID())
	if err != nil {
		return err
	}
	params := db.UpdatePersonParams{
		ID:                     pgconv.PgUUID(uid),
		Email:                  p.Email().String(),
		FirstName:              p.FirstName(),
		LastName:               p.LastName(),
		IsActive:               p.IsActive(),
		IsGloballySuspended:    p.IsGloballySuspended(),
		GlobalSuspensionReason: p.GlobalSuspensionReason(),
		GloballySuspendedAt:    pgconv.PgTimestamp(p.GloballySuspendedAt()),
	}
	if params.CurrentSessions, err = sessionsToPg(p.Sessions()); err != nil {
		return err
	}
	if err := q.UpdatePerson(ctx, params); err != nil {
		// The only unique key a person write can collide on is the email (an
		// email change racing another person's sign-up or change).
		if isUniqueViolation(err) {
			return person.ErrEmailTaken
		}
		return fmt.Errorf("person repo: update: %w", err)
	}
	return nil
}

// drainPersonEvents maps Person aggregate events to V1 integration events
// and writes them to the outbox. Person is global; outbox row carries
// uuid.Nil (RLS passes under TxScopePlatform).
func drainPersonEvents(ctx context.Context, tx pgx.Tx, p *person.Person) error {
	evs := p.PullEvents()
	if len(evs) == 0 {
		return nil
	}
	asAny := make([]any, len(evs))
	for i, e := range evs {
		asAny[i] = e
	}
	mapped, err := mapDomainEvents(asAny)
	if err != nil {
		return fmt.Errorf("person repo: map events: %w", err)
	}
	return writeOutboxEvents(ctx, tx, uuid.Nil, mapped)
}

func rowToPerson(row db.IdentityPerson) (*person.Person, error) {
	id := person.ID(pgconv.UUIDFromPg(row.ID).String())

	addr, err := email.New(row.Email)
	if err != nil {
		return nil, fmt.Errorf("person repo: hydrate email %q: %w", row.Email, err)
	}
	sessions, err := sessionsFromPg(row.CurrentSessions)
	if err != nil {
		return nil, err
	}
	snap := person.Snapshot{
		ID:                     id,
		Email:                  addr,
		FirstName:              row.FirstName,
		LastName:               row.LastName,
		IsActive:               row.IsActive,
		IsGloballySuspended:    row.IsGloballySuspended,
		GlobalSuspensionReason: row.GlobalSuspensionReason,
		GloballySuspendedAt:    pgconv.TimeFromPg(row.GloballySuspendedAt),
		Sessions:               sessions,
		CreatedAt:              pgconv.TimeFromPg(row.CreatedAt),
	}
	return person.UnmarshalFromDB(snap), nil
}

// hashToPg maps the person's credential onto the nullable password_hash column: no
// credential (an imported person awaiting activation) is NULL.
func hashToPg(h person.PasswordHash) *string {
	if h.IsZero() {
		return nil
	}
	v := h.String()
	return &v
}

// hashFromPg is the read side of [hashToPg]: NULL is no credential (the zero hash).
func hashFromPg(v *string) (person.PasswordHash, error) {
	if v == nil {
		return person.PasswordHash{}, nil
	}
	h, err := person.NewPasswordHash(*v)
	if err != nil {
		return person.PasswordHash{}, fmt.Errorf("person repo: hydrate password_hash: %w", err)
	}
	return h, nil
}

// sessionsToPg maps the person's current sessions (tenant id -> refresh-token family id; one
// device per login) onto the current_sessions JSON object. Every id is checked to be a UUID, so
// the guard's read (a ::uuid cast) never fails on a stored value.
func sessionsToPg(in map[string]person.SessionID) ([]byte, error) {
	out := make(map[string]string, len(in))
	for tenantID, s := range in {
		if _, err := uuid.Parse(tenantID); err != nil {
			return nil, fmt.Errorf("person repo: parse session tenant %q: %w", tenantID, err)
		}
		if _, err := uuid.Parse(s.String()); err != nil {
			return nil, fmt.Errorf("person repo: parse session %q: %w", s, err)
		}
		out[tenantID] = s.String()
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("person repo: encode current_sessions: %w", err)
	}
	return b, nil
}

// sessionsFromPg is the read side of [sessionsToPg].
func sessionsFromPg(v []byte) (map[string]person.SessionID, error) {
	var raw map[string]string
	if len(v) > 0 {
		if err := json.Unmarshal(v, &raw); err != nil {
			return nil, fmt.Errorf("person repo: hydrate current_sessions: %w", err)
		}
	}
	out := make(map[string]person.SessionID, len(raw))
	for tenantID, s := range raw {
		out[tenantID] = person.SessionID(s)
	}
	return out, nil
}

func parsePersonID(id person.ID) (uuid.UUID, error) {
	parsed, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, fmt.Errorf("person repo: parse id %q: %w", id, err)
	}
	return parsed, nil
}
