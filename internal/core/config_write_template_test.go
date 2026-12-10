package core

import (
	"testing"

	"github.com/gookit/goutil/x/assert"

	configtmpl "github.com/inhere/gofer/config"
	"github.com/inhere/gofer/internal/agent"
	cfgpkg "github.com/inhere/gofer/internal/config"
)

// A file written by `init server` (the embedded template: many comments and empty top-level
// keys) keeps every byte when a write only touches entries of the database.
func TestStoreUpdateKeepsInitTemplateFileBytes(t *testing.T) {
	_, cfgPath := initEnv(t)
	res, err := InitServer(InitServerOptions{Path: cfgPath, Template: configtmpl.ExampleYAML, Store: true})
	assert.NoErr(t, err)
	assert.NotEq(t, "", res.StoreID)

	loaded, _, err := cfgpkg.Load(cfgPath)
	assert.NoErr(t, err)
	merged, st, err := PrepareServerStore(loaded, cfgPath)
	assert.NoErr(t, err)
	cr, err := Build(merged, WithConfigPath(cfgPath), WithAgentDetector(agent.NoopDetector{}), WithStore(st))
	assert.NoErr(t, err)
	t.Cleanup(func() { _ = cr.Close() })

	before := readBytes(t, cfgPath)
	assert.NoErr(t, cr.UpdateBy("alice", func(next *cfgpkg.Config) error {
		if next.Roles == nil {
			next.Roles = map[string]cfgpkg.RoleConfig{}
		}
		next.Roles["r1"] = cfgpkg.RoleConfig{SystemPrompt: "hi"}
		return nil
	}))
	assert.Eq(t, before, readBytes(t, cfgPath))
	_, ok := storedEntries(t, st)["roles.r1"]
	assert.True(t, ok)
}

// With the template file, a change of an entry the file declares still rewrites the file.
func TestStoreUpdateWritesInitTemplateFileForFileEntry(t *testing.T) {
	_, cfgPath := initEnv(t)
	_, err := InitServer(InitServerOptions{Path: cfgPath, Template: configtmpl.ExampleYAML, Store: true})
	assert.NoErr(t, err)
	loaded, _, err := cfgpkg.Load(cfgPath)
	assert.NoErr(t, err)
	merged, st, err := PrepareServerStore(loaded, cfgPath)
	assert.NoErr(t, err)
	cr, err := Build(merged, WithConfigPath(cfgPath), WithAgentDetector(agent.NoopDetector{}), WithStore(st))
	assert.NoErr(t, err)
	t.Cleanup(func() { _ = cr.Close() })

	before := readBytes(t, cfgPath)
	assert.NoErr(t, cr.Update(func(next *cfgpkg.Config) error {
		next.Server.Language = "en"
		return nil
	}))
	after := readBytes(t, cfgPath)
	assert.NotEq(t, before, after)
	assert.Contains(t, after, "language: en")
	assert.Len(t, storedEntries(t, st), 0)
}
