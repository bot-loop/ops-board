CREATE TABLE candidate (
  fingerprint      TEXT    PRIMARY KEY CHECK (length(fingerprint) = 64),
  service          TEXT    NOT NULL,
  method           TEXT    NOT NULL,
  route            TEXT    NOT NULL,
  rule_id          TEXT    NOT NULL,
  state            TEXT    NOT NULL CHECK (state IN ('open', 'suppressed', 'issued', 'resolved')),
  level_ms         REAL    NOT NULL,
  slow_days        INTEGER NOT NULL,
  first_seen_on    TEXT    NOT NULL,
  last_seen_on     TEXT    NOT NULL,
  return_count     INTEGER NOT NULL DEFAULT 0 CHECK (return_count >= 0),
  returned_on      TEXT,
  resolved_on      TEXT,
  suppressed_by    TEXT,
  suppress_reason  TEXT,
  suppressed_until TEXT,
  issue_ref        TEXT,
  changed_at       INTEGER NOT NULL,
  UNIQUE (service, method, route, rule_id),
  CHECK ((state = 'suppressed') = (suppressed_by IS NOT NULL)),
  CHECK ((suppressed_by IS NULL) = (suppress_reason IS NULL)),
  CHECK ((suppressed_by IS NULL) = (suppressed_until IS NULL)),
  CHECK (state <> 'issued' OR issue_ref IS NOT NULL),
  CHECK ((state = 'resolved') = (resolved_on IS NOT NULL))
) STRICT, WITHOUT ROWID;

CREATE TABLE candidate_event (
  id          INTEGER PRIMARY KEY,
  fingerprint TEXT    NOT NULL REFERENCES candidate (fingerprint),
  at          INTEGER NOT NULL,
  date        TEXT,
  from_state  TEXT,
  to_state    TEXT    NOT NULL,
  cause       TEXT    NOT NULL,
  actor       TEXT,
  detail      TEXT
) STRICT;
CREATE INDEX candidate_event_fp ON candidate_event (fingerprint, id);

CREATE TABLE evaluation (
  rule_id      TEXT    PRIMARY KEY,
  date         TEXT    NOT NULL,
  rule_version TEXT    NOT NULL,
  evaluated_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
