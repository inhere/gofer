package commands

import (
	"fmt"
	"os"
	"strings"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
	"github.com/inhere/gofer/internal/privfile"
)

// `gofer config migrate` and `gofer config export` (配置入库 P2 T6). Both are thin clients: the
// migration and the merged read run in the server (it owns the database lock and the
// configuration write transaction). Only `config export --offline` works on the files of a
// stopped server, under the database lock.

func newConfigMigrateCmd() *gcli.Command {
	return &gcli.Command{
		Name: "migrate",
		Desc: cliText("cli.config.migrate.desc"),
		Help: `Moves a file-mode deployment into store mode. The server does the work, under its
configuration write lock:

  - entries that apply on reload move into the database; entries that apply after a restart or
    that run commands (hooks, triggers, MCP servers, verify commands, ...) stay in the file
  - callers of the file that are not the root administrator move into the user table; their
    tokens are stored as hashes (a token_env is read in the server process)
  - each file that is replaced is first copied to <name>.pre-migrate-<time>.bak (mode 0600;
    it holds plaintext tokens, keep it safe or destroy it)
  - the configuration read back from the new files and the database must equal the one the
    migration started from, otherwise nothing changes

Run --dry-run first: it lists where everything goes, the comments that would be lost, duplicate
and weak tokens, and whatever blocks the migration. To go back to an earlier version, restore
the .bak file(s) before starting the older binary; users created after the migration need new
tokens after a rollback.

  gofer config migrate --dry-run
  gofer config migrate
  gofer config migrate --root-admin ops   # no caller has can_admin yet: promote ops`,
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			bindServerFlags(c)
			c.BoolOpt(&configOpts.dryRun, "dry-run", "", false, "report what would happen and change nothing")
			c.StrOpt(&configOpts.rootAdmin, "root-admin", "", "", "the caller that becomes the root administrator when none exists (stays in the file)")
		},
		Func: runConfigMigrate,
	}
}

func newConfigExportCmd() *gcli.Command {
	return &gcli.Command{
		Name: "export",
		Desc: cliText("cli.config.export.desc"),
		Help: `Prints the configuration the server runs with: file entries, database entries and users
as one YAML document (a user's token hash is never shown). Secret fields are masked;
--include-secrets shows them and needs the root administrator. A worker stored in the database
has only its token hash (never the token), shown with --include-secrets; a worker still in the
file keeps the literal token the file holds. -o writes the document to a file with mode 0600.

--offline reads the files and the database of a stopped server directly (it takes the database
lock, so it refuses while a server is running); there --include-secrets needs no permission,
because whoever can read the database file can read the secrets anyway.

  gofer config export
  gofer config export --include-secrets -o backup.yaml
  gofer config export --offline -c /etc/gofer/config.yaml`,
		Config: func(c *gcli.Command) {
			bindConfigOffline(c)
			bindServerFlags(c)
			c.BoolOpt(&configOpts.includeSecrets, "include-secrets", "", false, "show secret values (root administrator; offline: always allowed)")
			c.StrOpt(&configOpts.output, "output", "o", "", "write the YAML to this file (mode 0600) instead of stdout")
		},
		Func: runConfigExport,
	}
}

func runConfigMigrate(c *gcli.Command, _ []string) error {
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return errorx.Failf(configExitErr, "config migrate runs on the server: %v", err)
	}
	return runConfigMigrateWith(c, cli)
}

// runConfigMigrateWith is the test seam.
func runConfigMigrateWith(c *gcli.Command, cli *client.Client) error {
	res, err := cli.MigrateConfig(configOpts.dryRun, configOpts.rootAdmin)
	if err != nil {
		return errorx.Failf(configExitErr, "config migrate: %v (the server must be running; migrate is executed by it)", err)
	}
	printMigrateResult(c, res)
	if len(res.Blockers) > 0 {
		return errorx.Failf(configExitErr, "%d blocker(s): fix them, then run the migration again", len(res.Blockers))
	}
	return nil
}

func printMigrateResult(c *gcli.Command, res config.MigrateResult) {
	if res.DryRun {
		c.Println("DRY RUN: nothing was changed")
	}
	c.Println("\nentries")
	pathW := len("PATH")
	for _, e := range res.Entries {
		pathW = max(pathW, len(e.Path))
	}
	c.Printf("  %-*s  %-5s  %s\n", pathW, "PATH", "DEST", "REASON")
	for _, e := range res.Entries {
		c.Printf("  %-*s  %-5s  %s\n", pathW, e.Path, e.Dest, e.Reason)
	}
	if len(res.Users) > 0 {
		c.Println("\nusers")
		idW := len("ID")
		for _, u := range res.Users {
			idW = max(idW, len(u.ID))
		}
		c.Printf("  %-*s  %-5s  %s\n", idW, "ID", "DEST", "REASON")
		for _, u := range res.Users {
			c.Printf("  %-*s  %-5s  %s\n", idW, u.ID, u.Dest, u.Reason)
		}
	}
	c.Println("\nfiles")
	for _, f := range res.Files {
		c.Printf("  %s: %s\n", f.Path, f.Summary)
		if f.Backup != "" {
			c.Printf("    backup: %s (mode 0600, holds plaintext tokens)\n", f.Backup)
		}
		for _, l := range f.LostComments {
			c.Printf("    comment lost: %s\n", l)
		}
	}
	printList(c, "high-risk (stay in the file in this stage)", res.HighRisk)
	for _, g := range res.DuplicateTokens {
		c.Printf("\nduplicate token: %s\n", strings.Join(g, ", "))
	}
	for _, w := range res.WeakTokens {
		c.Printf("weak token: %s (%s) - rotate it\n", w.ID, w.Reason)
	}
	printList(c, "blockers", res.Blockers)
	printList(c, "warnings", res.Warnings)
	if res.Verified {
		c.Println("\nverified: the configuration read back equals the one before")
	}
	if !res.DryRun && res.StoreID != "" {
		c.Printf("\nmigrated; store id %s\n", res.StoreID)
	}
	printList(c, "notes", res.Notes)
}

func printList(c *gcli.Command, title string, items []string) {
	if len(items) == 0 {
		return
	}
	c.Printf("\n%s\n", title)
	for _, it := range items {
		c.Printf("  - %s\n", it)
	}
}

func runConfigExport(c *gcli.Command, _ []string) error {
	var out []byte
	var err error
	if configOpts.offline {
		path, perr := offlineConfigPath()
		if perr != nil {
			return perr
		}
		out, err = core.ExportOffline(path, configOpts.includeSecrets)
	} else {
		cli, cerr := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
		if cerr != nil {
			return errorx.Failf(configExitErr, "config export reads from the server: %v (use --offline for a stopped server)", cerr)
		}
		out, err = cli.ExportConfig(configOpts.includeSecrets)
	}
	if err != nil {
		return errorx.Failf(configExitErr, "config export: %v", err)
	}
	if configOpts.output == "" {
		c.Print(string(out))
		return nil
	}
	if err := writePrivateFile(configOpts.output, out); err != nil {
		return errorx.Failf(configExitErr, "config export: %v", err)
	}
	c.Println(fmt.Sprintf("wrote %s (mode 0600)", configOpts.output))
	return nil
}

// writePrivateFile writes data to path with mode 0600, tightening an existing file too.
func writePrivateFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if err := privfile.Secure(path, privfile.Full); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
