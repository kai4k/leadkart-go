CREATE TABLE pgtest_sortgate.fresh (id uuid PRIMARY KEY, tenant_id uuid NOT NULL); CREATE INDEX idx_sortgate_fresh ON pgtest_sortgate.fresh (tenant_id, id);
