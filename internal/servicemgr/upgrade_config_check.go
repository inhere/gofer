package servicemgr

import (
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
)

// checkUpgradeConfig is the managed-upgrade pre-flight for the configuration (配置入库 P2
// T3, design D3): the file must load, and — when the deployment keeps entries or callers
// in the database — the MERGED configuration must validate, so a stored entry that is no
// longer acceptable stops the upgrade while the old server still runs instead of failing
// the new one at start.
//
// It runs in the CURRENT upgrade helper (the candidate binary is never executed) and is
// read-only: the database is opened read-only, never migrated and never locked, so it
// coexists with the running server.
func checkUpgradeConfig(configFile string) error {
	cfg, path, err := config.Load(configFile)
	if err != nil {
		return err
	}
	_, err = core.ReadOnlyMerge(cfg, path)
	return err
}
