package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/redis/go-redis/v9"
	"github.com/redis/go-redis/v9/maintnotifications"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
)

// replayCommand is the worker's one operator command: `replay-dead-letter -handler <name> -message-id <id>`
// delivers a dead letter of a replay-safe handler again, whatever it failed for (docs/runbooks/dead-letters.md,
// "Replay-safe handlers that failed without timing out"). The replay-safe set is what the worker's own module
// wiring marks, read the way the worker reads it, so this command and the replay job can never disagree on
// which handlers may be delivered again; a handler outside it is refused. No router runs and no event is handled
// here: the dead letter goes back on the outbox, and the running worker delivers it.
const replayCommand = "replay-dead-letter"

const replayUsage = "usage: leadkart-worker " + replayCommand + " -handler <handler name> -message-id <dead letter's message id>"

func parseReplayArgs(args []string) (handler, messageID string, err error) {
	fs := flag.NewFlagSet(replayCommand, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&handler, "handler", "", "the replay-safe handler the dead letter belongs to")
	fs.StringVar(&messageID, "message-id", "", "the dead letter's message id")
	if err := fs.Parse(args); err != nil {
		return "", "", errors.New(replayUsage)
	}
	if handler == "" || messageID == "" || fs.NArg() != 0 {
		return "", "", errors.New(replayUsage)
	}
	return handler, messageID, nil
}

// runReplay wires the modules like the worker (without connecting to Redis or starting anything) and replays.
func runReplay(ctx context.Context, args []string, out io.Writer) error {
	handler, messageID, err := parseReplayArgs(args)
	if err != nil {
		return err
	}
	cfg, err := config.LoadWorker()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelWarn}))
	pool, err := pg.NewPool(ctx, cfg.Postgres.DSN, pg.PoolConfig{IncludeQueryParameters: false})
	if err != nil {
		return fmt.Errorf("pgxpool: %w", err)
	}
	defer pool.Close()
	redisCli := redis.NewClient(&redis.Options{
		Addr: cfg.Redis.Addr, Password: cfg.Redis.Password, DB: cfg.Redis.DB,
		MaintNotificationsConfig: &maintnotifications.Config{Mode: maintnotifications.ModeDisabled},
	})
	defer func() { _ = redisCli.Close() }()
	hybridCache, err := cache.New(cache.Config{L1MaxItems: hybridCacheL1MaxItems, L2: redisCli, Logger: logger})
	if err != nil {
		return fmt.Errorf("hybrid cache: %w", err)
	}
	defer hybridCache.Close()
	modules, _, err := wireModules(newHostDeps(pool, hybridCache, logger, time.Now), river.NewWorkers(), cfg.JWT.SigningKey)
	if err != nil {
		return err
	}
	var handlers []cqrs.EventHandler
	for _, m := range modules {
		handlers = append(handlers, m.handlers...)
	}
	replayer := messaging.NewDeadLetterReplayer(pool, logger, messaging.ReplaySafeHandlerNames(handlers))
	n, err := replayer.ReplayNow(ctx, time.Now(), handler, messageID)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no dead letter of %s with message id %s waits for a replay (none exists, or each was replayed already)", handler, messageID)
	}
	_, err = fmt.Fprintf(out, "replayed %d dead letter(s) of %s (message %s): the worker delivers it next\n", n, handler, messageID)
	return err
}
