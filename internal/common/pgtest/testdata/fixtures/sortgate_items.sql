-- pgtest_sortgate.items: 40 companies of 500 rows (sortgateCompanies x sortgateRowsEach), two indexes.
CREATE SCHEMA IF NOT EXISTS pgtest_sortgate;
CREATE TABLE pgtest_sortgate.items (
	id        uuid PRIMARY KEY,
	tenant_id uuid NOT NULL,
	name      text NOT NULL,
	note      text NOT NULL,
	label     text NOT NULL);
CREATE INDEX idx_sortgate_tenant_name ON pgtest_sortgate.items (tenant_id, name, id);
CREATE INDEX idx_sortgate_note ON pgtest_sortgate.items (note);
INSERT INTO pgtest_sortgate.items (id, tenant_id, name, note, label)
	SELECT md5('item-' || g)::uuid, md5('company-' || (g % 40))::uuid, md5('name-' || g), md5('note-' || g), md5('label-' || g)
	FROM generate_series(1, 20000) g;
