CREATE TABLE meta (
  id                INTEGER PRIMARY KEY CHECK (id = 1),
  relative_accuracy REAL    NOT NULL
) STRICT;

CREATE TABLE endpoint_window (
  window_start  INTEGER NOT NULL CHECK (window_start % 3600 = 0),
  service       TEXT    NOT NULL,
  method        TEXT    NOT NULL,
  route         TEXT    NOT NULL,
  request_count INTEGER NOT NULL CHECK (request_count > 0),
  error_count   INTEGER NOT NULL CHECK (error_count BETWEEN 0 AND request_count),
  revision      INTEGER NOT NULL CHECK (revision > 0),
  sketch        BLOB    NOT NULL,
  PRIMARY KEY (window_start, service, method, route)
) STRICT, WITHOUT ROWID;

CREATE TABLE window_stats (
  window_start INTEGER PRIMARY KEY CHECK (window_start % 3600 = 0),
  received     INTEGER NOT NULL DEFAULT 0,
  accepted     INTEGER NOT NULL DEFAULT 0,
  no_service   INTEGER NOT NULL DEFAULT 0,
  no_route     INTEGER NOT NULL DEFAULT 0,
  raw_route    INTEGER NOT NULL DEFAULT 0,
  no_method    INTEGER NOT NULL DEFAULT 0,
  key_limit    INTEGER NOT NULL DEFAULT 0,
  CHECK (received = accepted + no_service + no_route + raw_route + no_method + key_limit)
) STRICT;

CREATE TABLE ingested_document (
  sha256      BLOB    PRIMARY KEY CHECK (length(sha256) = 32),
  ingested_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE INDEX ingested_document_at ON ingested_document (ingested_at);
