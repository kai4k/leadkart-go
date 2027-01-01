// wire_identity.go — the worker side of the Identity module: the subscribers that keep sessions and
// security stamps honest, the hand-over results, the phantom failed-login purge and the daily retention
// purge.
package main

import (
	"context"
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/jobs"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityjobs "github.com/leadkart/leadkart-go/internal/identity/app/jobs"
	"github.com/leadkart/leadkart-go/internal/identity/ports/subscribers"
)

// wireIdentity wires Identity's subscribers and its purge jobs. signingKey is the server secret the
// phantom lockout repository is built with (the purge never touches a key; it deletes by age);
// results is the hand-over results subscriber the hand-over wiring built.
func wireIdentity(deps hostDeps, workers *river.Workers, signingKey string, results *subscribers.HandoverResults) (moduleWiring, error) {
	pool, tx, logger := deps.Pool, deps.Tx, deps.Log
	subWiring := buildSubscriberWiring(tx, deps.Cache)
	handlers := subscribers.Handlers(subWiring.Families, subWiring.StampCache, logger, time.Now)
	handlers = append(handlers, subscribers.HandoverResultHandlers(results)...)

	// Identity: purge dead rows of the phantom failed-login counter (ADR 0068 D12) and of the known
	// browsers' failed-password counters (ADR 0079 amendment) in the same job.
	// The repository is built with the same server secret the API uses, but the
	// purge never touches a key; it deletes by age.
	phantomLockout := adapters.NewPhantomLockoutRepository(pool, tx, []byte(signingKey))
	deviceCounts := adapters.NewDeviceCountRepository(pool, tx)
	if err := river.AddWorkerSafely(workers, identityjobs.NewLoginPhantomPurgeWorker(phantomLockout, logger, time.Now).
		AlsoPurging(deviceCounts).AlsoPurging(deviceCounts.TrustPurger())); err != nil {
		return moduleWiring{}, fmt.Errorf("register login phantom purge worker: %w", err)
	}
	// Inbox dedup rows and dead sessions' tokens are technical copies (not business data, ADR 0071):
	// without this they grow for ever.
	if err := river.AddWorkerSafely(workers, jobs.NewRetentionPurgeWorker(logger, time.Now,
		func(ctx context.Context, now time.Time) (int, error) { return messaging.PurgeInbox(ctx, pool, now) },
		subWiring.Families.PurgeDeadTokens,
	)); err != nil {
		return moduleWiring{}, fmt.Errorf("register retention purge worker: %w", err)
	}
	if err := river.AddWorkerSafely(workers, identityjobs.NewDrugLicenceExpiryScanWorker(
		adapters.NewDrugLicenceExpiryRepository(tx), logger, time.Now)); err != nil {
		return moduleWiring{}, fmt.Errorf("register drug licence expiry scan worker: %w", err)
	}
	return moduleWiring{
		handlers: handlers,
		periodics: []*river.PeriodicJob{
			river.NewPeriodicJob(
				river.PeriodicInterval(identityjobs.LoginPhantomPurgeInterval),
				func() (river.JobArgs, *river.InsertOpts) {
					return identityjobs.LoginPhantomPurgeJob{}, nil
				},
				&river.PeriodicJobOpts{RunOnStart: false},
			),
			jobs.RetentionPurgePeriodicJob(),
			river.NewPeriodicJob(
				river.PeriodicInterval(24*time.Hour),
				func() (river.JobArgs, *river.InsertOpts) { return identityjobs.DrugLicenceExpiryScanJob{}, nil },
				&river.PeriodicJobOpts{RunOnStart: true},
			),
		},
	}, nil
}

// subscriberWiring groups the repos + cache facade the cmd/worker
// subscribers need. Constructed inside the worker process — distinct
// from cmd/api's identityWiring which carries Issuer + StampValidator
// (request-path concerns the worker doesn't have).
type subscriberWiring struct {
	Persons    *adapters.PersonRepository
	Families   *adapters.RefreshTokenFamilyRepository
	StampCache *adapters.SecurityStampCache
}

// buildSubscriberWiring constructs the minimal wiring set the
// subscriber-side of Identity needs. Tests can call this directly with
// a database transactor + miniredis-backed HybridCache.
func buildSubscriberWiring(tx *pg.Transactor, hybridCache *cache.HybridCache) subscriberWiring {
	pool := tx.Pool()
	persons := adapters.NewPersonRepository(pool, tx)
	families := adapters.NewRefreshTokenFamilyRepository(pool, tx)
	stampCache := adapters.NewSecurityStampCache(hybridCache, adapters.NewLoginRepository(pool, tx))
	return subscriberWiring{
		Persons:    persons,
		Families:   families,
		StampCache: stampCache,
	}
}
