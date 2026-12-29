-- Times are Unix seconds (UTC). Credentials are never stored here.
CREATE TABLE source (
  id           TEXT PRIMARY KEY,
  kind         TEXT NOT NULL,
  status       TEXT NOT NULL,          -- ok, error, skipped
  last_scan_at INTEGER                 -- NULL until a scan ran
);

CREATE TABLE resource (
  id           TEXT PRIMARY KEY,       -- fingerprint
  source_id    TEXT NOT NULL REFERENCES source(id),
  kind         TEXT NOT NULL,
  type         TEXT NOT NULL,
  external_id  TEXT NOT NULL,
  name         TEXT NOT NULL,
  account      TEXT NOT NULL,
  region       TEXT NOT NULL,
  namespace    TEXT NOT NULL,
  owner        TEXT NOT NULL,
  team         TEXT NOT NULL,
  tags         TEXT NOT NULL,          -- JSON object
  monthly_cost REAL NOT NULL,
  last_seen    INTEGER NOT NULL
);
CREATE INDEX resource_source ON resource(source_id, kind);

CREATE TABLE metric_daily (
  resource_id TEXT NOT NULL REFERENCES resource(id) ON DELETE CASCADE,
  day         TEXT NOT NULL,           -- YYYY-MM-DD, UTC
  name        TEXT NOT NULL,
  value       REAL NOT NULL,
  PRIMARY KEY (resource_id, day, name)
) WITHOUT ROWID;
CREATE INDEX metric_daily_day ON metric_daily(day);

CREATE TABLE rule (
  id       TEXT PRIMARY KEY,
  area     TEXT NOT NULL,
  severity TEXT NOT NULL,
  params   TEXT NOT NULL,              -- JSON object
  enabled  INTEGER NOT NULL
);

CREATE TABLE finding (
  id               INTEGER PRIMARY KEY,
  rule_id          TEXT NOT NULL REFERENCES rule(id),
  resource_id      TEXT NOT NULL REFERENCES resource(id),
  fingerprint      TEXT NOT NULL UNIQUE,
  status           TEXT NOT NULL CHECK (status IN ('open', 'snoozed', 'muted', 'resolved')),
  severity         TEXT NOT NULL,
  est_saving_month REAL NOT NULL,
  title            TEXT NOT NULL,
  why              TEXT NOT NULL,
  fix_snippet      TEXT NOT NULL,
  fix_destructive  INTEGER NOT NULL,
  first_seen       INTEGER NOT NULL,
  last_seen        INTEGER NOT NULL,
  snoozed_until    INTEGER
);
CREATE INDEX finding_status ON finding(status);
CREATE INDEX finding_resource ON finding(resource_id);

CREATE TABLE evidence (
  finding_id  INTEGER NOT NULL REFERENCES finding(id) ON DELETE CASCADE,
  key         TEXT NOT NULL,
  value       TEXT NOT NULL,
  observed_at INTEGER NOT NULL,
  PRIMARY KEY (finding_id, key)
) WITHOUT ROWID;

CREATE TABLE action_log (
  finding_id INTEGER NOT NULL REFERENCES finding(id) ON DELETE CASCADE,
  actor      TEXT NOT NULL,
  action     TEXT NOT NULL,
  at         INTEGER NOT NULL
);
CREATE INDEX action_log_finding ON action_log(finding_id);
