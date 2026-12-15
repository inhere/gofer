package commands

import (
	"errors"
	"runtime"
	"strings"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
)

// runInitServer is the entry of `gofer init server`: it binds the flags and forwards to
// core.InitServer (database lock, probe, atomic write), then reports.
func runInitServer(c *gcli.Command, path, tmpl string) error {
	// An explicit --workspace declares that directory as the `default` project; without it
	// no default project is written (the runtime injects the built-in one).
	workspaceDir := ""
	if ws := strings.TrimSpace(initOpts.workspace); ws != "" && strings.TrimSpace(initOpts.adoptStore) == "" {
		extended, dir, err := withDeclaredWorkspace(tmpl, ws)
		if err != nil {
			return errorx.Failf(configExitErr, "%v", err)
		}
		tmpl, workspaceDir = extended, dir
	}
	res, err := core.InitServer(core.InitServerOptions{
		Path:     path,
		Template: tmpl,
		Force:    initOpts.force,
		AdoptID:  strings.TrimSpace(initOpts.adoptStore),
		AdoptDB:  strings.TrimSpace(initOpts.db),
		Store:    initOpts.store,
	})
	if err != nil {
		if errors.Is(err, core.ErrInitRefused) {
			return errorx.Failf(configExitErr, "%v", err)
		}
		return errorx.Failf(configExitErr, "init server: %v", err)
	}
	if workspaceDir != "" {
		if err := createWorkspaceDir(workspaceDir); err != nil {
			return errorx.Failf(configExitErr, "%v", err)
		}
	}
	printBuiltinAgentInstallWarnings(c, initAgentDetector)
	c.Printf("%s\n", cliText("cli.setup.init.server", "path", res.Path))
	if !config.IsDefaultLookupPath(res.Path) {
		c.Printf("%s\n", cliText("cli.setup.init.server_global_hint", "cmd", setConfigEnvCmd(runtime.GOOS, res.Path)))
	}
	c.Printf("database:    %s\n", res.DBPath)
	switch {
	case res.Adopted:
		c.Printf("store id:    %s (re-attached)\n", res.StoreID)
		c.Printf("root token:  %s\n", res.RootToken)
		c.Println("The root administrator token is shown only now: keep it (it is stored in the file you just wrote).")
	case res.FileMode:
		c.Println("The database already holds data but no configuration store: a file-mode configuration was written (no config_store marker).")
		c.Println("Run `gofer config migrate` to move the configuration into the database.")
	case res.StoreID != "":
		c.Printf("store id:    %s\n", res.StoreID)
	}
	return nil
}

// setConfigEnvCmd is the shell line that points GOFER_CONFIG at path: PowerShell syntax on
// Windows (the shell a Windows user most likely runs), POSIX export elsewhere.
func setConfigEnvCmd(goos, path string) string {
	if goos == "windows" {
		return `$env:GOFER_CONFIG="` + path + `"`
	}
	return "export GOFER_CONFIG=" + path
}
