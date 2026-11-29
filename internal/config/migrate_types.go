package config

import "errors"

// The request and answer of `gofer config migrate` (配置入库 P2 T6). They are defined here,
// with the config types both sides share, so the entry layer (httpapi, commands) can express
// the seam without importing the assembly layer that runs the migration (G021 / G022).

// ErrMigrateRefused marks a precondition the migration is not allowed to start without
// (already in store mode, no root administrator, a capability bit not yet converted, …).
var ErrMigrateRefused = errors.New("config migrate refused")

// ErrMigrateMismatch marks a migration whose read-back did not equal the configuration it
// started from: nothing was changed (files restored, transaction rolled back).
var ErrMigrateMismatch = errors.New("config migrate verification failed")

// MigrateOptions is the request of a migration.
type MigrateOptions struct {
	// DryRun reports what would happen and changes nothing.
	DryRun bool `json:"dry_run"`
	// RootAdmin names the caller that becomes the root administrator when the deployment
	// has none (it stays in the file with can_admin: true). Left empty when there is one.
	RootAdmin string `json:"root_admin,omitempty"`
	// Actor is the audited caller id (set by the entry layer, not by the client).
	Actor string `json:"-"`
}

// MigrateEntry is where one configuration entry goes.
type MigrateEntry struct {
	Path string `json:"path"`
	// Dest is "db" or "file".
	Dest   string `json:"dest"`
	Reason string `json:"reason,omitempty"`
	// HighRisk marks an entry or field that runs commands or grants the ability to.
	HighRisk bool `json:"high_risk,omitempty"`
}

// MigrateUser is where one caller of the file goes.
type MigrateUser struct {
	ID     string `json:"id"`
	Dest   string `json:"dest"`
	Reason string `json:"reason,omitempty"`
}

// MigrateFile summarises the rewrite of one configuration file.
type MigrateFile struct {
	Path    string `json:"path"`
	Summary string `json:"summary"`
	// Backup is the path of the pre-migration copy (set by a real run).
	Backup string `json:"backup,omitempty"`
	// LostComments are the comment lines of the file the rewrite drops (the comments of the
	// blocks that are re-rendered).
	LostComments []string `json:"lost_comments,omitempty"`
}

// MigrateWeakToken is a hand-set token the weak-token rule flags.
type MigrateWeakToken struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// MigrateResult is what a migration (or its dry run) reports.
type MigrateResult struct {
	DryRun bool `json:"dry_run"`
	// StoreID is the id written to the database and the marker (empty in a dry run that
	// would mint a new one).
	StoreID string         `json:"store_id,omitempty"`
	Entries []MigrateEntry `json:"entries"`
	Users   []MigrateUser  `json:"users"`
	Files   []MigrateFile  `json:"files"`
	// DuplicateTokens lists groups of identities (caller ids, `server.token`) that share one
	// token.
	DuplicateTokens [][]string         `json:"duplicate_tokens,omitempty"`
	WeakTokens      []MigrateWeakToken `json:"weak_tokens,omitempty"`
	// HighRisk lists the high-risk entries and fields; they stay in the file in this stage.
	HighRisk []string `json:"high_risk,omitempty"`
	// Blockers are the preconditions that fail: a dry run lists them, a real run refuses.
	Blockers []string `json:"blockers,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Notes are things the operator has to know after the migration (backups, token_env).
	Notes []string `json:"notes,omitempty"`
	// Verified is true when the configuration read back from the rewritten files and the
	// database equals the one the migration started from.
	Verified bool `json:"verified"`
	// Backups are the pre-migration copies; they hold plaintext tokens.
	Backups []string `json:"backups,omitempty"`
}
