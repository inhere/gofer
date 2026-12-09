package jobstore

// guestSchemaStmts are the tables of the guest chat (design 2026-12-09-guest-chat-design.md):
// a guest group bound to one of the owner's sessions, its members, their conversation with the
// owner side, the text files they exchanged and an audit trail. All of them are new tables with
// their indexes only (IF NOT EXISTS) and nothing here references a column that only a migration
// adds (G057), so Open creates them on a pre-existing database as well.
//
// Tokens are never stored: invite_hash / token_hash are the hex SHA-256 of the token.
var guestSchemaStmts = []string{
	`CREATE TABLE IF NOT EXISTS guest_groups (
  id            TEXT PRIMARY KEY,
  title         TEXT NOT NULL DEFAULT '',
  project       TEXT NOT NULL DEFAULT '',
  session_id    TEXT NOT NULL DEFAULT '',
  owner         TEXT NOT NULL DEFAULT '',
  invite_hash   TEXT NOT NULL DEFAULT '',
  status        TEXT NOT NULL DEFAULT 'open',
  close_reason  TEXT NOT NULL DEFAULT '',
  limits_json   TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  expires_at    INTEGER NOT NULL,
  closed_at     INTEGER NOT NULL DEFAULT 0,
  notice_at     INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE INDEX IF NOT EXISTS idx_guest_groups_status ON guest_groups(status, expires_at)`,
	`CREATE TABLE IF NOT EXISTS guest_members (
  id          TEXT PRIMARY KEY,
  group_id    TEXT NOT NULL,
  name        TEXT NOT NULL,
  name_lc     TEXT NOT NULL,
  token_hash  TEXT NOT NULL,
  view_hash   TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL DEFAULT 'active',
  client_info TEXT NOT NULL DEFAULT '',
  ip          TEXT NOT NULL DEFAULT '',
  joined_at   INTEGER NOT NULL,
  left_at     INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_guest_members_name ON guest_members(group_id, name_lc)`,
	`CREATE INDEX IF NOT EXISTS idx_guest_members_token ON guest_members(token_hash)`,
	`CREATE TABLE IF NOT EXISTS guest_messages (
  group_id   TEXT NOT NULL,
  id         INTEGER NOT NULL,
  member_id  TEXT NOT NULL,
  dir        TEXT NOT NULL,
  body       TEXT NOT NULL DEFAULT '',
  files_json TEXT NOT NULL DEFAULT '',
  author     TEXT NOT NULL DEFAULT '',
  secret_hit TEXT NOT NULL DEFAULT '',
  woken      INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  read_at    INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (group_id, id)
)`,
	`CREATE INDEX IF NOT EXISTS idx_guest_messages_member ON guest_messages(group_id, member_id, id)`,
	`CREATE TABLE IF NOT EXISTS guest_files (
  id         TEXT PRIMARY KEY,
  group_id   TEXT NOT NULL,
  member_id  TEXT NOT NULL,
  name       TEXT NOT NULL DEFAULT '',
  size       INTEGER NOT NULL DEFAULT 0,
  msg_id     INTEGER NOT NULL DEFAULT 0,
  by_owner   INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_guest_members_view ON guest_members(view_hash)`,
	`CREATE INDEX IF NOT EXISTS idx_guest_files_group ON guest_files(group_id, member_id)`,
	`CREATE INDEX IF NOT EXISTS idx_guest_files_orphan ON guest_files(msg_id, created_at)`,
	`CREATE TABLE IF NOT EXISTS guest_events (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  group_id  TEXT NOT NULL,
  member_id TEXT NOT NULL DEFAULT '',
  kind      TEXT NOT NULL,
  detail    TEXT NOT NULL DEFAULT '',
  actor     TEXT NOT NULL DEFAULT '',
  ip        TEXT NOT NULL DEFAULT '',
  at        INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_guest_events_group ON guest_events(group_id, id)`,
}
