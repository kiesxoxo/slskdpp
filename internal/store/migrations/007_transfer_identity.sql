-- Never recycle a public transfer ID after clearing history.
ALTER TABLE downloads RENAME TO old_downloads;
DROP INDEX downloads_user_file;
CREATE TABLE downloads (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    username     TEXT    NOT NULL,
    filename     TEXT    NOT NULL,  -- remote path
    size         INTEGER NOT NULL,
    dest         TEXT    NOT NULL,  -- path under the downloads directory
    state        TEXT    NOT NULL,
    bytes        INTEGER NOT NULL DEFAULT 0,
    attempts     INTEGER NOT NULL DEFAULT 0,
    error        TEXT    NOT NULL DEFAULT '',
    tried_users  TEXT    NOT NULL DEFAULT '',  -- newline-separated earlier sources
    next_attempt INTEGER NOT NULL DEFAULT 0,   -- unix ms
    created      INTEGER NOT NULL,             -- unix ms
    updated      INTEGER NOT NULL,
    completed    INTEGER NOT NULL DEFAULT 0,
    batch TEXT NOT NULL DEFAULT '',
    original_user TEXT NOT NULL DEFAULT '',
    original_file TEXT NOT NULL DEFAULT '',
    exact_dest INTEGER NOT NULL DEFAULT 0,
    transfer_id TEXT NOT NULL UNIQUE
);

CREATE INDEX downloads_user_file ON downloads (username, filename);

INSERT INTO downloads SELECT *, username, filename, 0,
    printf('00000000-0000-4000-8000-%012x', id)
FROM old_downloads;
DROP TABLE old_downloads;
ALTER TABLE download_batches ADD COLUMN search_id TEXT NOT NULL DEFAULT '';
