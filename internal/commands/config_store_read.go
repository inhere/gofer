package commands

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/project"
)

// config_store_read.go is the ONE place a command learns which project table it must
// work from when the deployment keeps its configuration in the database
// (config-into-db P2, T7). A config file carrying `config_store: {id: …}` is a store
// deployment: projects (and the other entries) live in the database and the SERVER
// merges them at load, so a command that reads the file alone answers from an
// incomplete table — `job run` silently fell back to `default`, `project ls` missed
// every database project. Every such command now asks the server (GET /v1/meta,
// which is the same table the server serves) in store mode and keeps reading the
// file, byte for byte, otherwise.
//
// The read goes through serverOnlyChoice so a server that is not running is reported
// as such ("this command works through the running server") instead of silently
// answering from the file: in store mode the file is NOT the truth.

// serverProjectList asks the server for its live project list (GET /v1/meta).
//
// The connection flags are the shared jobConnOpts (--server/--token + GOFER_SERVER_*),
// exactly what `project ls --remote` uses, so the two paths cannot disagree.
func serverProjectList() ([]client.ProjectMeta, error) {
	ch := serverOnlyChoice()
	cli, err := ch.client()
	if err != nil {
		return nil, err
	}
	projs, err := cli.ListProjects()
	return projs, ch.wrap(err)
}

// projectTable is the project lookup a command works against: either the config
// file's own table (file mode, unchanged behaviour) or the server's list (store
// mode).
type projectTable struct {
	// store marks a table that came from the SERVER: cfg may then hold no projects at
	// all, so every lookup has to read projs.
	store bool
	cfg   *config.Config
	projs []client.ProjectMeta
}

// storeProjectTable builds the table for cfg: file mode wraps the loaded config as
// it is, store mode replaces the (possibly incomplete) file table with the server's
// one. A nil cfg is only ever seen where the caller could not load a config at all,
// and keeps the pre-store "nothing to match" answer.
func storeProjectTable(cfg *config.Config) (projectTable, error) {
	if cfg == nil || !cfg.HasStoreMarker() {
		return projectTable{cfg: cfg}, nil
	}
	projs, err := serverProjectList()
	if err != nil {
		return projectTable{}, err
	}
	return projectTable{store: true, projs: projs}, nil
}

// storeMode reports whether the table came from the server, i.e. whether the command
// is running against a store deployment. Callers that print a source label use it.
func (t projectTable) storeMode() bool { return t.store }

// match finds the project owning cwd (host or container path, longest prefix wins)
// and the matched root, with the same tie rule as project.ResolveByCwd.
func (t projectTable) match(cwd string) (key, root string, ok bool) {
	if t.store {
		return client.MatchProjectPath(t.projs, cwd)
	}
	if t.cfg == nil {
		return "", "", false
	}
	return t.cfg.ProjectMatchForPath(cwd)
}

// resolve is match plus the cwd relative to the matched root, the shape `job run`
// and `schedule add` need. File mode goes through project.ResolveByCwd, i.e. exactly
// the call the pre-store code made; store mode rebuilds the relative path from the
// root /v1/meta reported.
func (t projectTable) resolve(cwd string) (key, rel string, ok bool) {
	if t.store {
		k, root, found := client.MatchProjectPath(t.projs, cwd)
		if !found {
			return "", "", false
		}
		return k, relCwdFor(root, cwd), true
	}
	if t.cfg == nil {
		return "", "", false
	}
	return project.ResolveByCwd(t.cfg, cwd)
}

// hostPath returns the project's host path ("" when unknown): the default-project
// fallback reports it, and caller code keeps its "no host path → no default project"
// decision.
func (t projectTable) hostPath(key string) string {
	if t.store {
		for _, p := range t.projs {
			if p.Key == key {
				if p.HostPath != "" {
					return p.HostPath
				}
				return p.ContainerPath
			}
		}
		return ""
	}
	if t.cfg == nil {
		return ""
	}
	return t.cfg.Projects[key].HostPath
}

// projectConfigs renders the table as config.ProjectConfig values so the existing
// local renderers (`project ls`) keep working unchanged. Store mode maps the fields
// /v1/meta carries and leaves the rest zero — a server-side path view is not part of
// that payload.
func (t projectTable) projectConfigs() map[string]config.ProjectConfig {
	if !t.store {
		if t.cfg == nil {
			return nil
		}
		return t.cfg.Projects
	}
	out := make(map[string]config.ProjectConfig, len(t.projs))
	for _, p := range t.projs {
		out[p.Key] = config.ProjectConfig{
			HostPath:       p.HostPath,
			ContainerPath:  p.ContainerPath,
			DefaultAgent:   p.DefaultAgent,
			AllowedAgents:  p.AllowedAgents,
			AllowedRunners: p.AllowedRunners,
			AllowExec:      p.AllowExec,
		}
	}
	return out
}

// injectedProjects is the built-in project set of the table (what the list renderer
// marks "内置").
func (t projectTable) injectedProjects() map[string]bool {
	out := make(map[string]bool, len(t.projs))
	if !t.store {
		if t.cfg != nil {
			return t.cfg.InjectedProjects()
		}
		return out
	}
	for _, p := range t.projs {
		if p.Injected {
			out[p.Key] = true
		}
	}
	return out
}

// relCwdFor is the cwd relative to the matched root (".", the answer
// project.ResolveByCwd gives, when they are the same directory).
func relCwdFor(root, cwd string) string {
	if root == "" {
		return cwd
	}
	rel, err := filepath.Rel(root, cwd)
	if err != nil {
		return cwd
	}
	return strings.TrimSpace(rel)
}

// storeModeRegistry reports whether this node's config file marks a store deployment,
// i.e. whether the registry (and the rest of the entries) lives in the database. An
// unreadable or missing file is file mode: the command then keeps the pre-store path,
// which reports the load error itself.
func storeModeRegistry() bool {
	cfg, _, err := config.Load(config.InputCfgFile)
	return err == nil && cfg != nil && cfg.HasStoreMarker()
}

// addProjectViaServer registers one project in a store deployment through the
// server's project API (PUT /v1/projects/{key}) — writing the config file there would
// be shadowed by the database, the silent split T7 removes.
//
// The API body carries the fields projectWriteReq declares; exchange_subdir /
// result_subdir are not among them, so a caller that asked for one is refused instead
// of being told a value was stored that the server never saw. The flag defaults are not a
// request: only a value other than projectAddDefault*Subdir counts as one.
func addProjectViaServer(c *gcli.Command, key string, proj config.ProjectConfig, force bool) error {
	if (proj.ExchangeSubdir != "" && proj.ExchangeSubdir != projectAddDefaultExchangeSubdir) ||
		(proj.ResultSubdir != "" && proj.ResultSubdir != projectAddDefaultResultSubdir) {
		return fmt.Errorf("a store deployment keeps projects in the database, whose write API has no exchange_subdir/result_subdir: set them on the project entry in the config file instead")
	}
	ch := serverOnlyChoice()
	cli, err := ch.client()
	if err != nil {
		return err
	}
	if !force {
		if projs, lerr := cli.ListProjects(); lerr == nil {
			for _, p := range projs {
				if p.Key == key {
					return fmt.Errorf("project %q already exists on the server (use --force to overwrite)", key)
				}
			}
		}
	}
	hostPath, containerPath := proj.HostPath, proj.ContainerPath
	defaultAgent := proj.DefaultAgent
	allowedAgents, allowedRunners := proj.AllowedAgents, proj.AllowedRunners
	allowExec := proj.AllowExec
	res, err := cli.SaveProject(key, client.ProjectWrite{
		HostPath:       &hostPath,
		ContainerPath:  &containerPath,
		DefaultAgent:   &defaultAgent,
		AllowedAgents:  &allowedAgents,
		AllowedRunners: &allowedRunners,
		AllowExec:      &allowExec,
	})
	if err != nil {
		return ch.wrap(err)
	}
	c.Printf("project %q saved to the server (%s)\n", res.Key, res.HostPath)
	return nil
}

// removeProjectViaServer drops one project from a store deployment's registry through
// the server API (DELETE /v1/projects/{key}). The built-in `default` project is refused
// by the server with a conflict, which is reported as the same message the file path
// uses so an operator sees one rule either way.
func removeProjectViaServer(c *gcli.Command, key string) error {
	ch := serverOnlyChoice()
	cli, err := ch.client()
	if err != nil {
		return err
	}
	if err := cli.DeleteProject(key); err != nil {
		if client.StatusOf(err) == http.StatusConflict {
			return errors.New(cliText("err.builtin_project"))
		}
		return ch.wrap(err)
	}
	c.Printf("project %q removed from the server (config store)\n", key)
	return nil
}
