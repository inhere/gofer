package httpapi

import (
	"slices"

	"github.com/inhere/gofer/internal/config"
)

// The configuration source of this server (配置入库 P2 T8, design
// docs/design/2026-11-03-config-into-db-design.md §架构 · web).
//
// In store mode (the configuration file carries the `config_store` marker) an entry may
// come from the file, from the database, or from both — the file value being in effect
// and the stored one shadowed. The console shows that per entry, so GET /v1/config
// publishes it next to the values: `store` says which mode the server runs from (and
// the store id, so an operator can tell two stores apart) and `entry_sources` maps
// every entry the server knows a source for to that source.
//
// In FILE mode `entry_sources` is empty: every value comes from the file, so a source
// column would say the same thing on every row and the page looks exactly as before.

// storeView is the `store` block of GET /v1/config.
type storeView struct {
	// Mode is "file" (the file owns everything) or "store" (entries merged from the
	// database over the file).
	Mode string `json:"mode"`
	// ID is the id written in the `config_store` marker, present only in store mode. It
	// is the whole id; shortening it for display is the reader's business.
	ID string `json:"id,omitempty"`
}

// buildStoreView reports the mode this configuration was loaded from.
func buildStoreView(cfg *config.Config) storeView {
	if cfg == nil || !cfg.StoreMerged() {
		return storeView{Mode: "file"}
	}
	id, _ := cfg.StoreMarkerID()
	return storeView{Mode: "store", ID: id}
}

// buildRestartEntries lists the entries a write STAGES (their placement says "read at
// process start"), or nil in file mode: the console marks an editable field of such an
// entry as "takes effect after a restart" before the value is written, and after a write
// `pending_restart` says which ones actually wait. File mode has no such field — a
// restart-class entry is not writable there at all.
//
// Two sources: the entries the configuration actually holds (config.SplitForStore), and
// the fixed `server.<field>` keys of the class (config.FixedRestartEntryPaths) whether or
// not the configuration sets them — a field never set yet (a store deployment that never
// configured `server.web_base_url`) otherwise gained the mark only after its first save,
// which is exactly the save that needed it. Map entries (`runners.<key>`) stay limited to
// the entries that exist: one is restart-class by VALUE (type peer-http), which is known
// per entry alone.
func buildRestartEntries(cfg *config.Config) []string {
	if cfg == nil || !cfg.StoreMerged() {
		return nil
	}
	var out []string
	for _, e := range config.SplitForStore(cfg) {
		if cfg.IsRestartEntry(e.Path) {
			out = append(out, e.Path)
		}
	}
	out = append(out, config.FixedRestartEntryPaths()...)
	slices.Sort(out)
	return slices.Compact(out)
}

// buildEntrySources renders the entry → source map, or nil in file mode (the key is
// omitted then).
func buildEntrySources(cfg *config.Config) map[string]string {
	if cfg == nil || !cfg.StoreMerged() {
		return nil
	}
	sources := cfg.EntrySources()
	if len(sources) == 0 {
		return nil
	}
	out := make(map[string]string, len(sources))
	for path, source := range sources {
		out[path] = string(source)
	}
	return out
}
