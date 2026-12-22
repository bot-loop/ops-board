CREATE TABLE issue_baseline (
  fingerprint TEXT NOT NULL, ref TEXT NOT NULL, created_at INTEGER NOT NULL,
  p50_ms REAL, requests INTEGER NOT NULL, days INTEGER NOT NULL,
  PRIMARY KEY (fingerprint, ref)
) STRICT, WITHOUT ROWID;
