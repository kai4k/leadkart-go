-- Stand-in system views so the seed probes validate in sqlc. Not migrations.
CREATE TABLE pg_indexes (
    schemaname text,
    indexname  text,
    indexdef   text
);

CREATE TABLE pg_stat_activity (
    pid             int,
    datname         text,
    wait_event_type text,
    query           text
);
