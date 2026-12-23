CREATE TABLE pgtest_sortgate.others (id uuid PRIMARY KEY, tenant_id uuid NOT NULL);
INSERT INTO pgtest_sortgate.others SELECT md5('o' || g)::uuid, md5('c')::uuid FROM generate_series(1, 300) g;
CREATE TABLE pgtest_sortgate.vacuumed (id uuid PRIMARY KEY, tenant_id uuid NOT NULL);
INSERT INTO pgtest_sortgate.vacuumed SELECT md5('v' || g)::uuid, md5('c')::uuid FROM generate_series(1, 300) g;
CREATE SCHEMA pgtest_sortgate_twin;
CREATE TABLE pgtest_sortgate_twin.items (id uuid PRIMARY KEY, tenant_id uuid NOT NULL, name text NOT NULL);
INSERT INTO pgtest_sortgate_twin.items SELECT md5('t' || g)::uuid, md5('c')::uuid, 'n' FROM generate_series(1, 300) g;
ANALYZE pgtest_sortgate_twin.items;
-- analysed, by someone who is not the test's seed
ANALYZE pgtest_sortgate.others;
