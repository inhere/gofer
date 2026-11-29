package commands

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
)

// The offline repair commands under `config` (配置入库 P2 T5): `config store show|rebuild`,
// `config doctor`, `config entry rm`. Each needs --offline (they work on the database file
// of a stopped server, under the database lock) and forwards to internal/core.

// configOfflineStdin is where `config entry rm` reads its confirmation (a test seam).
var configOfflineStdin io.Reader = os.Stdin

func newConfigStoreCmd() *gcli.Command {
	return &gcli.Command{
		Name: "store",
		Desc: "Inspect and repair the database configuration store (offline, server stopped)",
		Subs: []*gcli.Command{
			{
				Name: "show",
				Desc: "Print the store id, entry and user counts and has_data of a database (--offline)",
				Config: func(c *gcli.Command) {
					bindConfigOffline(c)
					c.StrOpt(&configOpts.db, "db", "", "", "database file to read (default: the one the configuration resolves to)")
				},
				Func: runConfigStoreShow,
			},
			{
				Name: "rebuild",
				Desc: "Give an empty database a new store id and renew the marker in the configuration file (--offline)",
				Config: func(c *gcli.Command) {
					bindConfigOffline(c)
				},
				Func: runConfigStoreRebuild,
			},
		},
	}
}

func newConfigEntryCmd() *gcli.Command {
	return &gcli.Command{
		Name: "entry",
		Desc: "Repair stored configuration entries (offline, server stopped)",
		Subs: []*gcli.Command{
			{
				Name: "rm",
				Desc: "Delete one stored entry after printing its old value (--offline)",
				Config: func(c *gcli.Command) {
					bindConfigOffline(c)
					c.BoolOpt(&configOpts.yes, "yes", "y", false, "delete without asking")
					c.AddArg("path", "entry path, e.g. agents.claude or server.notification", true)
				},
				Func: runConfigEntryRm,
			},
		},
	}
}

func newConfigDoctorCmd() *gcli.Command {
	return &gcli.Command{
		Name: "doctor",
		Desc: "Check every stored configuration entry and list the broken ones (--offline)",
		Config: func(c *gcli.Command) {
			bindConfigOffline(c)
		},
		Func: runConfigDoctor,
	}
}

// bindConfigOffline binds -c and --offline, which every command of this file takes.
func bindConfigOffline(c *gcli.Command) {
	bindConfigFlag(c)
	c.BoolOpt(&configOpts.offline, "offline", "", false, "work on the database file directly; needs the server stopped (it holds the database lock)")
}

func requireOffline(what string) error {
	if configOpts.offline {
		return nil
	}
	return errorx.Failf(configExitErr, "%s works on a stopped server's database: add --offline", what)
}

// offlineConfigPath is the configuration file the offline commands read.
func offlineConfigPath() (string, error) {
	path, err := config.Resolve(config.InputCfgFile)
	if err != nil {
		return "", errorx.Failf(configExitErr, "%v", err)
	}
	if path == "" {
		return "", errorx.Failf(configExitErr, "no configuration file found: pass -c/--config")
	}
	return path, nil
}

func runConfigStoreShow(c *gcli.Command, _ []string) error {
	if err := requireOffline("config store show"); err != nil {
		return err
	}
	db := strings.TrimSpace(configOpts.db)
	if db == "" {
		path, err := offlineConfigPath()
		if err != nil {
			return err
		}
		ins, err := core.DBPathOfConfigFile(path)
		if err != nil {
			return errorx.Failf(configExitErr, "%v", err)
		}
		db = ins.DBPath
	}
	show, err := core.StoreShowOffline(db)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	id := show.StoreID
	if id == "" {
		id = "(none)"
	}
	c.Printf("database:    %s\n", show.DBPath)
	c.Printf("store id:    %s\n", id)
	c.Printf("entries:     %d\n", show.Entries)
	c.Printf("users:       %d\n", show.Users)
	c.Printf("has_data:    %t\n", show.HasData)
	return nil
}

func runConfigStoreRebuild(c *gcli.Command, _ []string) error {
	if err := requireOffline("config store rebuild"); err != nil {
		return err
	}
	path, err := offlineConfigPath()
	if err != nil {
		return err
	}
	res, err := core.StoreRebuildOffline(path)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	c.Printf("database:    %s\n", res.DBPath)
	c.Printf("file:        %s\n", res.File)
	c.Printf("store id:    %s -> %s\n", orDash(res.OldID), res.NewID)
	c.Println("The marker in the file was renewed; every other byte of it is unchanged.")
	return nil
}

func runConfigDoctor(c *gcli.Command, _ []string) error {
	if err := requireOffline("config doctor"); err != nil {
		return err
	}
	path, err := offlineConfigPath()
	if err != nil {
		return err
	}
	rep, err := core.DoctorOffline(path)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	c.Printf("database:    %s\n", rep.DBPath)
	c.Printf("entries:     %d\n", rep.Entries)
	for _, p := range rep.Bad {
		c.Printf("BAD  %s: %s\n", p.Path, firstLine(p.Err))
	}
	if rep.MergeErr != nil && len(rep.Bad) == 0 {
		c.Printf("merged configuration is invalid: %s\n", firstLine(rep.MergeErr))
	}
	if rep.OK() {
		c.Println("all stored entries are valid")
		return nil
	}
	c.Println("repair: `gofer config entry rm <path> --offline` removes a broken entry; `gofer auth caller repair <id> --offline` repairs a user row")
	return errorx.Failf(configExitErr, "%d broken entries", len(rep.Bad))
}

// firstLine keeps a decode error to its first line: the rest quotes the offending source
// lines, which may hold a secret.
func firstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}

func runConfigEntryRm(c *gcli.Command, args []string) error {
	if err := requireOffline("config entry rm"); err != nil {
		return err
	}
	entryPath := strings.TrimSpace(toolArg(c, args, 0, "path"))
	if entryPath == "" {
		return errorx.Failf(configExitErr, "config entry rm requires an entry <path>")
	}
	path, err := offlineConfigPath()
	if err != nil {
		return err
	}
	removed, err := core.EntryRmOffline(path, entryPath, func(masked string) (bool, error) {
		c.Printf("entry %s (secret values are masked):\n%s\n", entryPath, strings.TrimRight(masked, "\n"))
		if configOpts.yes {
			return true, nil
		}
		c.Printf("Delete it? [y/N] ")
		sc := bufio.NewScanner(configOfflineStdin)
		if !sc.Scan() {
			return false, errors.New("no confirmation on stdin: pass --yes to delete without asking")
		}
		switch strings.ToLower(strings.TrimSpace(sc.Text())) {
		case "y", "yes":
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	if !removed {
		c.Println("not deleted")
		return nil
	}
	c.Println(fmt.Sprintf("deleted entry %s (recorded in the config audit as %s)", entryPath, core.OfflineActor()))
	return nil
}
