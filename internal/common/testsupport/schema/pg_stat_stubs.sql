-- Stand-in system views so the lock probes validate in sqlc. Not migrations.
CREATE TABLE pg_stat_activity (
    pid             int,
    datname         text,
    wait_event_type text,
    query           text
);

CREATE TABLE pg_stat_database (
    datname   text,
    deadlocks bigint
);
