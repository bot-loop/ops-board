CREATE TABLE vote (
  fingerprint TEXT    NOT NULL,
  number      INTEGER NOT NULL,
  person      TEXT    NOT NULL,
  value       TEXT    NOT NULL CHECK (value IN ('needed', 'not_needed')),
  voted_at    INTEGER NOT NULL,
  PRIMARY KEY (fingerprint, number, person)
) STRICT, WITHOUT ROWID;
CREATE TABLE vote_event (
  id INTEGER PRIMARY KEY, fingerprint TEXT NOT NULL, number INTEGER NOT NULL,
  person TEXT NOT NULL, value TEXT NOT NULL, voted_at INTEGER NOT NULL
) STRICT;
CREATE TABLE muted (
  fingerprint TEXT NOT NULL, number INTEGER NOT NULL, severity TEXT NOT NULL,
  silence_id TEXT NOT NULL, muted_at INTEGER NOT NULL,
  PRIMARY KEY (fingerprint, number, severity)
) STRICT, WITHOUT ROWID;
CREATE TABLE mute_proposal (
  fingerprint TEXT NOT NULL, proposed_on TEXT NOT NULL, proposal_id TEXT NOT NULL,
  PRIMARY KEY (fingerprint, proposed_on)
) STRICT, WITHOUT ROWID;
