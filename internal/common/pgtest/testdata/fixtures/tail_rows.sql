CREATE SCHEMA IF NOT EXISTS pgtest_tail;
CREATE TABLE pgtest_tail.rows (
	seq       bigint GENERATED ALWAYS AS IDENTITY,
	id        uuid PRIMARY KEY,
	tenant_id uuid NOT NULL,
	parent_id uuid,
	name      text NOT NULL,
	note      text);
