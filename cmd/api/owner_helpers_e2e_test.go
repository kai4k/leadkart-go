//go:build integration

// arch-test:no-timeout-needed — every call carries t.Context(); no goroutines.
//
// arch-test:no-synctest — Postgres on the real clock.

package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ownerCount runs a count as the database owner (no row-level security in the way).
func ownerCount(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	ownerDo(t, pool, func(conn *pgx.Conn) error { return conn.QueryRow(t.Context(), sql, args...).Scan(&n) })
	return n
}

// ownerDo runs fn on a connection of the database owner to the fixture's database.
func ownerDo(t *testing.T, pool *pgxpool.Pool, fn func(*pgx.Conn) error) {
	t.Helper()
	dsn, ok := ownerDSNs.Load(pool)
	if !ok {
		t.Fatal("no owner connection recorded for this fixture")
	}
	conn, err := pgx.Connect(t.Context(), dsn.(string))
	if err != nil {
		t.Fatalf("owner connect: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	if err := fn(conn); err != nil {
		t.Fatalf("owner statement: %v", err)
	}
}
