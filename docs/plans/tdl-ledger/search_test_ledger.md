# search test ledger (ADR 0062)

Paths are under internal/search. No schema and no HTTP or database tests, so no service/.

- app/query/classify_test.go: keep; pure parsing of what the user typed.
- app/query/records_test.go: keep; orchestration: only permitted groups, order and limit, a slow or failed group answers partial.
