CREATE TABLE cache_window (
  window_start INTEGER NOT NULL CHECK (window_start % 3600 = 0),
  service      TEXT    NOT NULL,
  key_prefix   TEXT    NOT NULL,
  hits         INTEGER NOT NULL CHECK (hits >= 0),
  misses       INTEGER NOT NULL CHECK (misses >= 0),
  hit_ns       INTEGER NOT NULL CHECK (hit_ns >= 0),
  miss_ns      INTEGER NOT NULL CHECK (miss_ns >= 0),
  PRIMARY KEY (window_start, service, key_prefix),
  CHECK (hits + misses > 0)
) STRICT, WITHOUT ROWID;

CREATE TABLE cache_stats (
  window_start INTEGER PRIMARY KEY CHECK (window_start % 3600 = 0),
  received     INTEGER NOT NULL,
  accepted     INTEGER NOT NULL,
  no_service   INTEGER NOT NULL,
  bad_prefix   INTEGER NOT NULL,
  no_hit       INTEGER NOT NULL,
  key_limit    INTEGER NOT NULL,
  CHECK (received = accepted + no_service + bad_prefix + no_hit + key_limit)
) STRICT;
