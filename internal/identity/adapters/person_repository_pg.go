package adapters

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
// person, in order. A zero password hash is "" (the statement stores NULL).
func insertPersonsParams(ps []*person.Person) (db.InsertPersonsParams, error) {
	n := len(ps)
	out := db.InsertPersonsParams{
		Ids: make([]pgtype.UUID, 0, n), Emails: make([]string, 0, n), FirstNames: make([]string, 0, n),
		LastNames: make([]string, 0, n), PasswordHashes: make([]string, 0, n), SecurityStamps: make([]pgtype.UUID, 0, n),
		IsActives: make([]bool, 0, n), CreatedAts: make([]pgtype.Timestamptz, 0, n), MustChangePasswords: make([]bool, 0, n),
		TemporaryPasswordExpiresAts: make([]pgtype.Timestamptz, 0, n),
	}
	for _, p := range ps {
		uid, err := parsePersonID(p.ID())
		if err != nil {
			return db.InsertPersonsParams{}, err
		}
		stamp, err := uuid.Parse(p.SecurityStamp().String())
		if err != nil {
			return db.InsertPersonsParams{}, fmt.Errorf("person repo: parse security_stamp: %w", err)
		}
		out.Ids = append(out.Ids, pgconv.PgUUID(uid))
		out.Emails = append(out.Emails, p.Email().String())
		out.FirstNames = append(out.FirstNames, p.FirstName())
		out.LastNames = append(out.LastNames, p.LastName())
		out.PasswordHashes = append(out.PasswordHashes, p.PasswordHash().String())
		out.SecurityStamps = append(out.SecurityStamps, pgconv.PgUUID(stamp))
		out.IsActives = append(out.IsActives, p.IsActive())
		out.CreatedAts = append(out.CreatedAts, pgconv.PgRequiredTimestamp(p.CreatedAt()))
		out.MustChangePasswords = append(out.MustChangePasswords, p.MustChangePassword())
		out.TemporaryPasswordExpiresAts = append(out.TemporaryPasswordExpiresAts, pgconv.PgTimestamp(p.TemporaryPasswordExpiresAt()))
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
		stampBefore, sessionBefore := p.SecurityStamp(), p.CurrentSession()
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
		// The cached guard holds both: a rotated stamp or a new current session (one
		// device at a time) must reach every API instance at once.
		if p.SecurityStamp() != stampBefore || p.CurrentSession() != sessionBefore {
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

// UpdateAfterSuccessfulLogin satisfies [person.Repository]: one conditional
// statement (see sql/persons.sql) clears the counters unless a lock is in force.
func (r *PersonRepository) UpdateAfterSuccessfulLogin(ctx context.Context, id person.ID, now, ownLock time.Time) (person.LockoutClear, error) {
	uid, err := parsePersonID(id)
	if err != nil {
		return person.LockoutClear{}, err
	}
	var out person.LockoutClear
	err = r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).RegisterPersonSuccessfulLogin(ctx, db.RegisterPersonSuccessfulLoginParams{
			ID:      pgconv.PgUUID(uid),
			Now:     pgconv.PgRequiredTimestamp(now),
			OwnLock: pgconv.PgTimestamp(ownLock),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return person.ErrNotFound
			}
			return fmt.Errorf("person repo: register successful login: %w", err)
		}
		if !row.Cleared {
			out = person.LockoutClear{LockedUntil: pgconv.TimeFromPg(row.PrevLockedUntil)}
			return nil
		}
		out = person.LockoutClear{Cleared: true}
		// The attempt registered itself (count 1) before it was verified; anything
		// beyond that, or a lock that has expired, is a real unlock.
		if row.PrevFailedCount <= 1 && !row.PrevLockedUntil.Valid {
			return nil
		}
		mapped, err := mapDomainEvents([]any{person.AccountUnlockedEvent{PersonID: id, At: now.UTC()}})
		if err != nil {
			return fmt.Errorf("person repo: map events: %w", err)
		}
		return writeOutboxEvents(ctx, tx, uuid.Nil, mapped)
	})
	if err != nil {
		return person.LockoutClear{}, err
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

// UpdateAfterFailedLogin satisfies [person.Repository]: one atomic statement counts
// the attempt and applies the lock policy (see sql/persons.sql). The policy
// constants come from the aggregate, so Go and SQL cannot drift apart (an
// integration test replays sequences through both). The attempt that crosses the
// threshold also records [person.AccountLockedEvent] in the same transaction.
func (r *PersonRepository) UpdateAfterFailedLogin(ctx context.Context, id person.ID, now time.Time) (person.LockoutOutcome, error) {
	uid, err := parsePersonID(id)
	if err != nil {
		return person.LockoutOutcome{}, err
	}
	var out person.LockoutOutcome
	err = r.runInTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, err := r.q.WithTx(tx).RegisterPersonFailedLogin(ctx, db.RegisterPersonFailedLoginParams{
			ID:         pgconv.PgUUID(uid),
			Now:        pgconv.PgRequiredTimestamp(now),
			WindowSecs: person.LockoutWindow.Seconds(),
			MaxFailed:  person.MaxFailedLogins,
			LockSecs:   person.LockoutDuration.Seconds(),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return person.ErrNotFound
			}
			return fmt.Errorf("person repo: register failed login: %w", err)
		}
		out = person.LockoutOutcome{
			FailedCount: int(row.FailedLoginCount),
			LockedUntil: pgconv.TimeFromPg(row.LockedUntil),
		}
		prevActive := row.PrevLockedUntil.Valid && row.PrevLockedUntil.Time.After(now)
		out.JustLocked = out.LockedAt(now) && !prevActive
		if !out.JustLocked {
			return nil
		}
		mapped, err := mapDomainEvents([]any{person.AccountLockedEvent{
			PersonID:    id,
			LockedUntil: out.LockedUntil,
			FailedCount: out.FailedCount,
			At:          now,
		}})
		if err != nil {
			return fmt.Errorf("person repo: map events: %w", err)
		}
		return writeOutboxEvents(ctx, tx, uuid.Nil, mapped)
	})
	if err != nil {
		return person.LockoutOutcome{}, err
	}
	return out, nil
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
	stampUUID, err := uuid.Parse(p.SecurityStamp().String())
	if err != nil {
		return fmt.Errorf("person repo: parse security_stamp: %w", err)
	}
	params := db.InsertPersonParams{
		ID:                     pgconv.PgUUID(uid),
		Email:                  p.Email().String(),
		FirstName:              p.FirstName(),
		LastName:               p.LastName(),
		PasswordHash:           hashToPg(p.PasswordHash()),
		SecurityStamp:          pgconv.PgUUID(stampUUID),
		IsActive:               p.IsActive(),
		CreatedAt:              pgconv.PgRequiredTimestamp(p.CreatedAt()),
		IsGloballySuspended:    p.IsGloballySuspended(),
		GlobalSuspensionReason: p.GlobalSuspensionReason(),
		GloballySuspendedAt:    pgconv.PgTimestamp(p.GloballySuspendedAt()),
		MustChangePassword:     p.MustChangePassword(),
		FailedLoginCount:       int32(p.FailedLoginCount()), //nolint:gosec // bounded by MaxFailedLogins (=10)
		LockedUntil:            pgconv.PgTimestamp(p.LockedUntil()),
		LastFailedLoginAt:      pgconv.PgTimestamp(p.LastFailedLoginAt()),

		TemporaryPasswordExpiresAt: pgconv.PgTimestamp(p.TemporaryPasswordExpiresAt()),
	}
	if params.CurrentSessionID, err = sessionToPg(p.CurrentSession()); err != nil {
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
	stampUUID, err := uuid.Parse(p.SecurityStamp().String())
	if err != nil {
		return fmt.Errorf("person repo: parse security_stamp: %w", err)
	}
	params := db.UpdatePersonParams{
		ID:                     pgconv.PgUUID(uid),
		Email:                  p.Email().String(),
		FirstName:              p.FirstName(),
		LastName:               p.LastName(),
		PasswordHash:           hashToPg(p.PasswordHash()),
		SecurityStamp:          pgconv.PgUUID(stampUUID),
		IsActive:               p.IsActive(),
		IsGloballySuspended:    p.IsGloballySuspended(),
		GlobalSuspensionReason: p.GlobalSuspensionReason(),
		GloballySuspendedAt:    pgconv.PgTimestamp(p.GloballySuspendedAt()),
		MustChangePassword:     p.MustChangePassword(),
		FailedLoginCount:       int32(p.FailedLoginCount()), //nolint:gosec // bounded by MaxFailedLogins (=10)
		LockedUntil:            pgconv.PgTimestamp(p.LockedUntil()),
		LastFailedLoginAt:      pgconv.PgTimestamp(p.LastFailedLoginAt()),

		TemporaryPasswordExpiresAt: pgconv.PgTimestamp(p.TemporaryPasswordExpiresAt()),
	}
	if params.CurrentSessionID, err = sessionToPg(p.CurrentSession()); err != nil {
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
	hash, err := hashFromPg(row.PasswordHash)
	if err != nil {
		return nil, err
	}
	stamp, err := person.SecurityStampFromString(pgconv.UUIDFromPg(row.SecurityStamp).String())
	if err != nil {
		return nil, fmt.Errorf("person repo: hydrate security_stamp: %w", err)
	}
	snap := person.Snapshot{
		ID:                     id,
		Email:                  addr,
		FirstName:              row.FirstName,
		LastName:               row.LastName,
		PasswordHash:           hash,
		SecurityStamp:          stamp,
		IsActive:               row.IsActive,
		IsGloballySuspended:    row.IsGloballySuspended,
		GlobalSuspensionReason: row.GlobalSuspensionReason,
		GloballySuspendedAt:    pgconv.TimeFromPg(row.GloballySuspendedAt),
		MustChangePassword:     row.MustChangePassword,
		FailedLoginCount:       int(row.FailedLoginCount),
		LockedUntil:            pgconv.TimeFromPg(row.LockedUntil),
		LastFailedLoginAt:      pgconv.TimeFromPg(row.LastFailedLoginAt),
		CurrentSession:         sessionFromPg(row.CurrentSessionID),
		CreatedAt:              pgconv.TimeFromPg(row.CreatedAt),

		TemporaryPasswordExpiresAt: pgconv.TimeFromPg(row.TemporaryPasswordExpiresAt),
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

// sessionToPg maps the person's current session (a refresh-token family id) onto the
// nullable current_session_id column: zero is NULL.
func sessionToPg(s person.SessionID) (pgtype.UUID, error) {
	if s.IsZero() {
		return pgtype.UUID{}, nil
	}
	u, err := uuid.Parse(s.String())
	if err != nil {
		return pgtype.UUID{}, fmt.Errorf("person repo: parse current_session_id %q: %w", s, err)
	}
	return pgconv.PgUUID(u), nil
}

// sessionFromPg is the read side of [sessionToPg]: NULL is no session.
func sessionFromPg(v pgtype.UUID) person.SessionID {
	if !v.Valid {
		return ""
	}
	return person.SessionID(pgconv.UUIDFromPg(v).String())
}

func parsePersonID(id person.ID) (uuid.UUID, error) {
	parsed, err := uuid.Parse(id.String())
	if err != nil {
		return uuid.Nil, fmt.Errorf("person repo: parse id %q: %w", id, err)
	}
	return parsed, nil
}
