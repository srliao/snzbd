CREATE TABLE jobs (
	id            TEXT PRIMARY KEY,
	key           TEXT NOT NULL,
	name          TEXT NOT NULL,
	folder        TEXT NOT NULL,
	category      TEXT NOT NULL,
	source        TEXT NOT NULL,
	priority      INTEGER NOT NULL,
	position      INTEGER NOT NULL,
	state         TEXT NOT NULL,
	reason        TEXT NOT NULL,
	output_name   TEXT NOT NULL,
	output_path   TEXT NOT NULL,
	damaged       INTEGER NOT NULL,
	purge_pending INTEGER NOT NULL,
	added_at      INTEGER NOT NULL,
	finished_at   INTEGER,
	deleted_at    INTEGER
) STRICT;

-- A retry of a failed or deleted NZB must make a new job.
CREATE UNIQUE INDEX jobs_live_key ON jobs (key) WHERE state NOT IN ('failed', 'deleted');

CREATE TABLE nzbs (
	job_id TEXT PRIMARY KEY REFERENCES jobs (id) ON DELETE CASCADE,
	gz     BLOB NOT NULL
) STRICT;

CREATE TABLE progress (
	job_id     TEXT NOT NULL REFERENCES jobs (id) ON DELETE CASCADE,
	file_index INTEGER NOT NULL,
	done       BLOB NOT NULL,
	PRIMARY KEY (job_id, file_index)
) STRICT, WITHOUT ROWID;

CREATE TABLE reports (
	job_id     TEXT PRIMARY KEY REFERENCES jobs (id) ON DELETE CASCADE,
	body       TEXT NOT NULL,
	expires_at INTEGER
) STRICT;

CREATE TABLE settings (
	id                 INTEGER PRIMARY KEY CHECK (id = 1),
	api_key            TEXT NOT NULL,
	cleanup_arr_delete INTEGER NOT NULL,
	cleanup_days       INTEGER NOT NULL
) STRICT;

CREATE TABLE providers (
	position       INTEGER PRIMARY KEY,
	host           TEXT NOT NULL,
	port           INTEGER NOT NULL,
	username       TEXT NOT NULL,
	password       TEXT NOT NULL,
	connections    INTEGER NOT NULL,
	grp            INTEGER NOT NULL,
	pipeline_depth INTEGER NOT NULL
) STRICT;

CREATE TABLE categories (
	position   INTEGER PRIMARY KEY,
	name       TEXT NOT NULL UNIQUE,
	folder     TEXT NOT NULL,
	is_default INTEGER NOT NULL
) STRICT;
