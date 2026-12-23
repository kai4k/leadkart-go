CREATE TABLE pgtest_sortgate.claimed (id uuid PRIMARY KEY, tenant_id uuid NOT NULL);
INSERT INTO pgtest_sortgate.claimed SELECT md5('k' || g)::uuid, md5('c')::uuid FROM generate_series(1, 300) g;
CREATE TABLE pgtest_sortgate.unanalysed (id uuid PRIMARY KEY, tenant_id uuid NOT NULL);
-- before the test "began": somebody else's
ANALYZE pgtest_sortgate.claimed;
