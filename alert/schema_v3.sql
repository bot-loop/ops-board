CREATE TABLE block_proposal (
  gateway     TEXT    NOT NULL,
  cidr        TEXT    NOT NULL,
  seq         INTEGER NOT NULL CHECK (seq >= 1),
  proposal_id TEXT    NOT NULL UNIQUE CHECK (length(proposal_id) = 64),
  fingerprint TEXT    NOT NULL,
  number      INTEGER NOT NULL,
  ttl         INTEGER NOT NULL CHECK (ttl BETWEEN 1 AND 86400),
  proposed_at INTEGER NOT NULL,
  PRIMARY KEY (gateway, cidr, seq)
) STRICT, WITHOUT ROWID;
CREATE INDEX block_proposal_at ON block_proposal (proposed_at);
