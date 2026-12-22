CREATE TABLE occurrence (
  fingerprint  TEXT    NOT NULL CHECK (length(fingerprint) = 64),
  number       INTEGER NOT NULL CHECK (number >= 1),
  rule_id      TEXT    NOT NULL,
  rule_version TEXT    NOT NULL,
  subject      TEXT    NOT NULL,
  service      TEXT,
  severity     TEXT    NOT NULL CHECK (severity IN ('ticket', 'page')),
  code         TEXT    NOT NULL,
  fired_at     INTEGER NOT NULL,
  escalated_at INTEGER CHECK (escalated_at >= fired_at),
  resolved_at  INTEGER CHECK (resolved_at >= fired_at),
  PRIMARY KEY (fingerprint, number)
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX occurrence_open ON occurrence (fingerprint) WHERE resolved_at IS NULL;

CREATE TABLE notice (
  fingerprint TEXT    NOT NULL,
  number      INTEGER NOT NULL,
  severity    TEXT    NOT NULL CHECK (severity IN ('ticket', 'page')),
  kind        TEXT    NOT NULL,
  notified_at INTEGER NOT NULL,
  PRIMARY KEY (fingerprint, number, severity)
) STRICT, WITHOUT ROWID;
