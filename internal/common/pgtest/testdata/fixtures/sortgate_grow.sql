INSERT INTO pgtest_sortgate.items (id, tenant_id, name, note, label)
	SELECT md5('later-' || g)::uuid, md5('company-1')::uuid, md5('later-name-' || g), md5('later-note-' || g), md5('later-label-' || g) FROM generate_series(1, 5000) g;
