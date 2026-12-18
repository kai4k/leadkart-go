-- Person preferences — identity.person_preferences is non-RLS (one row per person, all companies).

-- name: InsertPersonPreferences :exec
INSERT INTO identity.person_preferences (
    person_id, palette, mode, dock, auto_hide_dock, density, transparency, shortcuts, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetPersonPreferences :one
SELECT person_id, palette, mode, dock, auto_hide_dock, density, transparency, updated_at, shortcuts
FROM   identity.person_preferences
WHERE  person_id = $1;

-- name: GetPersonPreferencesForUpdate :one
SELECT person_id, palette, mode, dock, auto_hide_dock, density, transparency, updated_at, shortcuts
FROM   identity.person_preferences
WHERE  person_id = $1
FOR UPDATE;

-- name: UpdatePersonPreferences :exec
UPDATE identity.person_preferences SET
    palette        = $2,
    mode           = $3,
    dock           = $4,
    auto_hide_dock = $5,
    density        = $6,
    transparency   = $7,
    shortcuts      = $8,
    updated_at     = $9
WHERE person_id = $1;
