# ADR 0095 — People (workdays, holidays, attendance) is its own module

**Status:** Accepted
**Date:** 2026-12-24

## Context

PBI-29 adds holidays, workday rules and attendance. None of them decides who may sign in or what a member may do, which is Identity's job, and attendance rows grow by one per member per working day.

## Decision

A new module `internal/people` with its own schema `people`, row-level security like every tenant table, and no DELETE privilege (ADR 0071). It reads Identity only through query handlers bound in `internal/host` (ADR 0085) and hears of sign-ins through Identity's integration events. Permissions stay in Identity's catalogue under `people.*`.

The business day uses the market's fixed offset from the commerce policy defaults.

## Consequences

Leave and other HR work joins this module, not Identity. A company outside the market's offset needs a company clock first.

## Fitness function

`TestArch_NoCrossModuleImports` keeps the module apart; `TestArch_EveryTenantTableHasRLSAndForce` and the privilege checks in `internal/common/pg` cover the `people` schema.
