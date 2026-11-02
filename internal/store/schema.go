package store

// Schema is applied at start. Every statement is idempotent so a restart on
// an existing database is a no-op. Changes to existing tables go through
// migrations below, keyed by user_version.
const schema = `
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS users (
	id      INTEGER PRIMARY KEY,
	name    TEXT NOT NULL UNIQUE,
	created TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS books (
	id           INTEGER PRIMARY KEY,
	title        TEXT NOT NULL,
	sort_title   TEXT NOT NULL,
	series       TEXT NOT NULL DEFAULT '',
	series_index REAL,
	publisher    TEXT NOT NULL DEFAULT '',
	pubdate      TEXT NOT NULL DEFAULT '',
	language     TEXT NOT NULL DEFAULT '',
	isbn         TEXT NOT NULL DEFAULT '',
	description  TEXT NOT NULL DEFAULT '',
	identifiers  TEXT NOT NULL DEFAULT '{}',
	file_size    INTEGER NOT NULL,
	file_hash    TEXT NOT NULL,
	has_cover    INTEGER NOT NULL DEFAULT 0,
	has_thumb    INTEGER NOT NULL DEFAULT 0,
	created      TEXT NOT NULL,
	updated      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS book_authors (
	book_id  INTEGER NOT NULL REFERENCES books(id) ON DELETE CASCADE,
	position INTEGER NOT NULL,
	name     TEXT NOT NULL,
	PRIMARY KEY (book_id, position)
);
CREATE INDEX IF NOT EXISTS book_authors_name ON book_authors(name);

-- One hash points at one book; a book may have several hashes (ADR 0006).
CREATE TABLE IF NOT EXISTS document_alias (
	hash    TEXT PRIMARY KEY,
	book_id INTEGER NOT NULL REFERENCES books(id) ON DELETE CASCADE
);

-- kosync rows, stored as received (ADR 0007). document is the client's hash.
CREATE TABLE IF NOT EXISTS progress (
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	document   TEXT NOT NULL,
	progress   TEXT NOT NULL,
	percentage REAL NOT NULL,
	device     TEXT NOT NULL,
	device_id  TEXT NOT NULL,
	timestamp  INTEGER NOT NULL,
	PRIMARY KEY (user_id, document)
);

-- What clients say about a document, per user (ADR 0013). A document's hash
-- may match no book, so this is not a column on books.
CREATE TABLE IF NOT EXISTS document_meta (
	user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	document     TEXT NOT NULL,
	filename     TEXT NOT NULL DEFAULT '',
	title        TEXT NOT NULL DEFAULT '',
	authors      TEXT NOT NULL DEFAULT '',
	isbn         TEXT NOT NULL DEFAULT '',
	asin         TEXT NOT NULL DEFAULT '',
	series       TEXT NOT NULL DEFAULT '',
	series_index REAL,
	extra        TEXT NOT NULL DEFAULT '',
	updated      TEXT NOT NULL,
	PRIMARY KEY (user_id, document)
);

-- CrossPoint clippings (ADR 0013). A deleted clipping stays as a tombstone so
-- that a device which has not heard yet cannot bring it back. revision orders
-- a user's changes and is the sync cursor.
CREATE TABLE IF NOT EXISTS clippings (
	user_id          INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	document         TEXT NOT NULL,
	id               TEXT NOT NULL,
	revision         INTEGER NOT NULL,
	spine            INTEGER NOT NULL DEFAULT 0,
	start_page       INTEGER NOT NULL DEFAULT 0,
	end_page         INTEGER NOT NULL DEFAULT 0,
	pages            INTEGER NOT NULL DEFAULT 1,
	start_word       INTEGER NOT NULL DEFAULT 0,
	end_word         INTEGER NOT NULL DEFAULT 0,
	words            INTEGER NOT NULL DEFAULT 0,
	para             INTEGER,
	chapter          TEXT NOT NULL DEFAULT '',
	text             TEXT NOT NULL DEFAULT '',
	created_at       INTEGER NOT NULL DEFAULT 0,
	layout_signature INTEGER NOT NULL DEFAULT 0,
	start_offset     INTEGER,
	end_offset       INTEGER,
	deleted          INTEGER NOT NULL DEFAULT 0,
	updated_at       INTEGER NOT NULL,
	PRIMARY KEY (user_id, document, id)
);
CREATE INDEX IF NOT EXISTS clippings_revision ON clippings(user_id, revision);

CREATE TABLE IF NOT EXISTS read_status (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	book_id INTEGER NOT NULL REFERENCES books(id) ON DELETE CASCADE,
	status  TEXT NOT NULL,
	updated TEXT NOT NULL,
	PRIMARY KEY (user_id, book_id)
);

CREATE TABLE IF NOT EXISTS shelf (
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	book_id INTEGER NOT NULL REFERENCES books(id) ON DELETE CASCADE,
	added   TEXT NOT NULL,
	PRIMARY KEY (user_id, book_id)
);

-- Device passwords (ADR 0010): one per reader, two digests.
CREATE TABLE IF NOT EXISTS devices (
	id          INTEGER PRIMARY KEY,
	user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	label       TEXT NOT NULL,
	pw_digest   TEXT NOT NULL,
	md5_digest  TEXT NOT NULL,
	created     TEXT NOT NULL,
	last_used   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sessions (
	id      TEXT PRIMARY KEY,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	csrf    TEXT NOT NULL,
	created TEXT NOT NULL,
	expires TEXT NOT NULL
);

-- Uploads awaiting review (ADR 0004). metadata and candidates are JSON.
CREATE TABLE IF NOT EXISTS staging (
	id         TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	filename   TEXT NOT NULL,
	file_hash  TEXT NOT NULL,
	metadata   TEXT NOT NULL,
	candidates TEXT NOT NULL,
	errors     TEXT NOT NULL,
	has_cover  INTEGER NOT NULL DEFAULT 0,
	created    TEXT NOT NULL
);
`

// migrations run in order, once each; a migration's index plus one is the
// user_version it leaves behind.
var migrations = []string{
	`ALTER TABLE progress ADD COLUMN position TEXT`, // JSON; ADR 0013
}
