CREATE TABLE candidate_v2 (
  fingerprint      TEXT    PRIMARY KEY CHECK (length(fingerprint) = 64),
  kind             TEXT    NOT NULL CHECK (kind IN ('slow_endpoint', 'log_error')),
  service          TEXT    NOT NULL,
  method           TEXT,
  route            TEXT,
  scope            TEXT,
  template         TEXT,
  rule_id          TEXT    NOT NULL,
  state            TEXT    NOT NULL CHECK (state IN ('open', 'suppressed', 'issued', 'resolved')),
  level_ms         REAL,
  slow_days        INTEGER,
  log_count        INTEGER CHECK (log_count > 0),
  log_days         INTEGER CHECK (log_days > 0),
  code_repo        TEXT,
  code_ref         TEXT, -- 상대 경로:줄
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
  CHECK ((method IS NULL) = (route IS NULL)),
  CHECK (kind <> 'slow_endpoint' OR route IS NOT NULL),
  CHECK ((kind = 'slow_endpoint') = (level_ms IS NOT NULL)),
  CHECK ((kind = 'slow_endpoint') = (slow_days IS NOT NULL)),
  CHECK ((kind = 'log_error') = (template IS NOT NULL)),
  CHECK ((kind = 'log_error') = (scope IS NOT NULL)),
  CHECK ((kind = 'log_error') = (log_count IS NOT NULL)),
  CHECK ((kind = 'log_error') = (log_days IS NOT NULL)),
  CHECK ((state = 'suppressed') = (suppressed_by IS NOT NULL)),
  CHECK ((suppressed_by IS NULL) = (suppress_reason IS NULL)),
  CHECK ((suppressed_by IS NULL) = (suppressed_until IS NULL)),
  CHECK (state <> 'issued' OR issue_ref IS NOT NULL),
  CHECK ((state = 'resolved') = (resolved_on IS NOT NULL))
) STRICT, WITHOUT ROWID;
INSERT INTO candidate_v2 (fingerprint, kind, service, method, route, rule_id, state, level_ms, slow_days, first_seen_on,
  last_seen_on, return_count, returned_on, resolved_on, suppressed_by, suppress_reason, suppressed_until, issue_ref, changed_at)
SELECT fingerprint, 'slow_endpoint', service, method, route, rule_id, state, level_ms, slow_days, first_seen_on,
  last_seen_on, return_count, returned_on, resolved_on, suppressed_by, suppress_reason, suppressed_until, issue_ref, changed_at
FROM candidate;
DROP TABLE candidate;
ALTER TABLE candidate_v2 RENAME TO candidate;
CREATE UNIQUE INDEX candidate_slow ON candidate (service, method, route, rule_id) WHERE kind = 'slow_endpoint';
CREATE UNIQUE INDEX candidate_log ON candidate (service, scope, template, rule_id) WHERE kind = 'log_error';
