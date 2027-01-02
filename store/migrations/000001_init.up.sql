-- 000001_init: the schema dead-drop already creates inline at startup.
-- Baselining existing databases: every statement is IF NOT EXISTS and matches
-- the old inline DDL exactly, so on a database the old code created this is a
-- no-op and just gets recorded in deaddrop.schema_migrations.
-- size is derivable from blob, but it's cheap, written once with the blob and
-- never updated, so it stays a plain column.
CREATE SCHEMA IF NOT EXISTS deaddrop;
CREATE TABLE IF NOT EXISTS deaddrop.secrets (
  id          TEXT PRIMARY KEY,
  blob        BYTEA NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL,
  expires_at  TIMESTAMPTZ NOT NULL,
  burn        BOOLEAN NOT NULL,
  size        BIGINT NOT NULL,
  fmt_version SMALLINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_secrets_expires ON deaddrop.secrets(expires_at);
CREATE TABLE IF NOT EXISTS deaddrop.stats (
  name  TEXT PRIMARY KEY,
  value BIGINT NOT NULL DEFAULT 0
);
