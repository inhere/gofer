package commands

import (
	"time"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
)

// config_store_view.go is where a command reads the MERGED configuration in a store
// deployment (config-into-db P2, T7b). T7 made commands take their PROJECT table from
// the server (config_store_read.go); this does the same for the scalar knobs the rest
// of the CLI reads out of the config — the deployment language, a project's stage
// switch, the memory synthesis citation, the release source of `worker add`.
//
// Two error policies, matching what the caller can do about a failure:
//
//   - storeConfigView REQUIRES the server. The command cannot answer without it (it
//     would silently print the file's stale value), so an unreachable server is an
//     error through serverOnlyChoice, exactly as the project table reads.
//   - storeConfigViewSoft tolerates one. The callers are the hook and prime paths (an
//     agent's tool call, the session opening): they have a documented default and must
//     never hold the agent back, so a failed read returns that default and no error.
//
// Both return ok=false in FILE mode, which is every deployment without the marker: the
// caller then keeps reading its own file, byte for byte, as before.

// storeConfigView fetches GET /v1/config when cfg belongs to a store deployment.
//
// ok=false means "not store mode, keep the file path"; a nil cfg is also file mode
// (the caller then reports whatever kept it from loading, as it always did).
func storeConfigView(cfg *config.Config) (client.ConfigView, bool, error) {
	if cfg == nil || !cfg.HasStoreMarker() {
		return client.ConfigView{}, false, nil
	}
	ch := serverOnlyChoice()
	cli, err := ch.client()
	if err != nil {
		return client.ConfigView{}, true, err
	}
	v, err := cli.Config()
	return v, true, ch.wrap(err)
}

// storeConfigViewSoft is storeConfigView for a caller that must not fail: any error
// (no client, no server, a bad answer) is reported as "no view" so the caller keeps its
// documented default, and the short timeout keeps a dead hub from delaying the agent.
func storeConfigViewSoft(cfg *config.Config, timeout time.Duration) (client.ConfigView, bool) {
	if cfg == nil || !cfg.HasStoreMarker() {
		return client.ConfigView{}, false
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return client.ConfigView{}, false
	}
	v, err := client.NewWithTimeout(cli.BaseURL(), cli.Token(), timeout).Config()
	if err != nil {
		return client.ConfigView{}, false
	}
	return v, true
}

// storeViewLanguage resolves the deployment language of a store-mode view the way
// config.Language does for a file: server.language, with the machine's system language
// behind "auto" / unset. It reuses the config package's own resolution so the two
// sources cannot drift.
func storeViewLanguage(v client.ConfigView) i18n.Lang {
	return (&config.Config{Server: config.ServerConfig{Language: v.Server.Language}}).Language()
}

// storeViewLanguageFor is storeViewLanguage overridden by the project's own language,
// the same order config.LanguageFor applies (an explicit "auto" on the project reads
// the machine's, which is what EffectiveLanguage already answers).
func storeViewLanguageFor(v client.ConfigView, project string) i18n.Lang {
	if p, ok := v.Project(project); ok {
		if l := (config.ProjectConfig{Language: p.Language}).EffectiveLanguage(); l != "" {
			return l
		}
	}
	return storeViewLanguage(v)
}

// viewProjectMetas projects the view's entries onto client.ProjectMeta, the shape the
// established cwd matcher (client.MatchProjectPath) takes — the same rule the store-mode
// project table uses, so a path maps to one project key everywhere.
func viewProjectMetas(v client.ConfigView) []client.ProjectMeta {
	out := make([]client.ProjectMeta, 0, len(v.Projects))
	for _, p := range v.Projects {
		out = append(out, client.ProjectMeta{
			Key:           p.Key,
			HostPath:      p.HostPath,
			ContainerPath: p.ContainerPath,
		})
	}
	return out
}
