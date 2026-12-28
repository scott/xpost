-- Personal LinkedIn, slice 2. Additive columns only. accounts is referenced
-- by other tables, so this migration does not rebuild it.

-- Phrases the owner does not want in this account's LinkedIn posts.
-- Newlines or commas separate them. Empty means none stored here.
-- XPOST_BANNED_TERMS is merged at lint time and is not written into this column.
ALTER TABLE accounts ADD COLUMN banned_terms TEXT NOT NULL DEFAULT '';

-- Local clock (HH:MM) used when a LinkedIn draft has no proposed time.
-- Empty means 08:30. X accounts leave it empty.
ALTER TABLE accounts ADD COLUMN default_clock TEXT NOT NULL DEFAULT '';
