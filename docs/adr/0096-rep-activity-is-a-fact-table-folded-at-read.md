# ADR 0096 — Rep activity is an insert-only fact table folded at read time

**Status:** Accepted
**Date:** 2026-12-25

## Context

PBI-32 needs counts per member per day (calls, orders, collections and so on) that are built from events only and stay the same when events are replayed or arrive out of order. The design (w4 activity model) proposed one projection table per metric family plus replicas of policy, sales targets and members.

## Decision

A new module `internal/analytics` with schema `analytics`. Each event becomes rows in one insert-only table, `facts`, keyed by the source record's identity, so a replay hits its own row. Metrics are a pure Go fold over facts at read time; order of arrival does not matter. There are no replicas: the reporting line, member names and the business-day offset are read through query handlers bound in `internal/host` (ADR 0085). Monthly activity targets are the module's only aggregate.

## Consequences

A new metric over facts already collected needs no migration or backfill. A read folds a period's facts in memory; if that grows too slow, add a per-day rollup table behind the same fold. Permissions stay in Identity's catalogue.

## Fitness function

`TestArch_NoCrossModuleImports` keeps the module apart; the privilege checks in `internal/common/pg` hold `facts` to SELECT and INSERT; `internal/analytics/service` replays events twice and in reverse order.
