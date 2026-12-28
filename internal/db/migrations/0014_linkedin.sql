-- Personal LinkedIn, slice 1. Columns are added in place. accounts and
-- drafts are referenced by other tables, so this migration does not rebuild
-- them (that fails while foreign_keys is on).

-- Where a draft is published. LinkedIn accounts keep kind 'x' (they share
-- the post queue machinery) and set network 'linkedin'. Blog rows, which
-- already use kind 'blog', are backfilled to network 'blog'.
ALTER TABLE accounts ADD COLUMN network TEXT NOT NULL DEFAULT 'x' CHECK (network IN ('x','linkedin','blog'));
UPDATE accounts SET network = 'blog' WHERE kind = 'blog';

-- Gap the dispatcher keeps after the previous post on this account.
-- X stays at 15 minutes. New LinkedIn accounts are inserted at 720 (12 hours).
ALTER TABLE accounts ADD COLUMN min_spacing_minutes INTEGER NOT NULL DEFAULT 15 CHECK (min_spacing_minutes >= 0);

-- Copied from the account when the draft is created, then left alone.
ALTER TABLE drafts ADD COLUMN network TEXT NOT NULL DEFAULT 'x' CHECK (network IN ('x','linkedin','blog'));
UPDATE drafts SET network = 'blog' WHERE kind = 'blog';
UPDATE drafts SET network = (SELECT a.network FROM accounts a WHERE a.handle = drafts.account)
	WHERE EXISTS (SELECT 1 FROM accounts a WHERE a.handle = drafts.account AND a.network != drafts.network);
CREATE INDEX drafts_network ON drafts(network, status, scheduled_at);

-- X and LinkedIn share oauth_states. Existing rows are X.
ALTER TABLE oauth_states ADD COLUMN provider TEXT NOT NULL DEFAULT 'x' CHECK (provider IN ('x','linkedin'));

-- One personal LinkedIn connection. Tokens are AES-GCM sealed with the
-- server key, AAD "li_connections:<account>:<field>". expires_at,
-- refresh_expires_at and connected_at are RFC3339 UTC. status 'expiring'
-- is also derived when 14 days or less remain. Self-serve Share on LinkedIn
-- issues no refresh token; refresh_enc stays null unless a later app sends one.
CREATE TABLE li_connections (
	account TEXT PRIMARY KEY REFERENCES accounts(handle) ON DELETE CASCADE,
	person_urn TEXT NOT NULL,
	name TEXT NOT NULL,
	picture_url TEXT NOT NULL DEFAULT '',
	access_enc BLOB NOT NULL,
	refresh_enc BLOB,
	expires_at TEXT NOT NULL,
	refresh_expires_at TEXT,
	scope TEXT NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('connected','expiring','reconnect')),
	last_error TEXT NOT NULL DEFAULT '',
	connected_at TEXT NOT NULL,
	generation INTEGER NOT NULL DEFAULT 1
);

-- LinkedIn-only fields for a draft. The body stays in draft_parts (one part).
-- One image or one PDF hangs off part_media. thumb_media_id is an image
-- for an explicit article card, never a PDF.
CREATE TABLE li_posts (
	draft_id INTEGER PRIMARY KEY REFERENCES drafts(id) ON DELETE CASCADE,
	visibility TEXT NOT NULL DEFAULT 'PUBLIC' CHECK (visibility IN ('PUBLIC','CONNECTIONS')),
	doc_title TEXT NOT NULL DEFAULT '',
	article_url TEXT NOT NULL DEFAULT '',
	article_title TEXT NOT NULL DEFAULT '',
	article_description TEXT NOT NULL DEFAULT '',
	thumb_media_id INTEGER REFERENCES media(id)
);
