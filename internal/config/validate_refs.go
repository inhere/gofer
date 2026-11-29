package config

import (
	"fmt"
	"maps"
	"slices"
)

// The refs switch of validate (配置入库 P2 T3, design §架构 `internal/config`).
//
// With the entries of a deployment split between the configuration file and the database,
// a file read WITHOUT its stored entries is a PARTIAL configuration: an agent's fallback
// may name an agent that lives in the database. validateWith(cfg, refs=false) therefore
// skips exactly the checks that look at another entry, and the merged configuration is
// always validated with refs=true. The skipped checks are:
//
//   - agents.<k>.fallback_agents and projects.<k>.agent_fallbacks candidates must exist
//     and be able to run work (checkFallbackCandidate)
//   - leader.agent must be a configured agent or role
//   - memory.synthesis.projects must name existing projects
//   - the MCP server references of server.mcp / agents.<k>.mcp / projects.<k>.mcp
//     (the server definitions themselves are still checked)
//   - the whole trigger check (owner caller, project, template), because a trigger
//     references callers and projects
//   - the capability gates require_{answer,admin,attach,tunnel}_capability (they need the
//     callers and the root administrator)
//   - mail.agents.<k>.agent must be an acp-agent (needs the agent entry)
//
// The `extends` reference of an agent is deferred the same way (see applyAgentExtends'
// lenient mode). Today every Load path validates with refs=true except a file that carries
// the store marker and was loaded without entries (LoadMerged decides, see refsEnabled).

// refsOnly returns list when reference checks run, nil otherwise.
func refsOnly(refs bool, list []string) []string {
	if refs {
		return list
	}
	return nil
}

// refsOnlyMap returns m when reference checks run, nil otherwise.
func refsOnlyMap(refs bool, m map[string][]string) map[string][]string {
	if refs {
		return m
	}
	return nil
}

// cfgIfRefs returns cfg when reference checks run, nil otherwise (a nil cfg makes
// MemoryConfig.validate skip its project-existence check).
func cfgIfRefs(cfg *Config, refs bool) *Config {
	if refs {
		return cfg
	}
	return nil
}

// agentsIfRefs returns the agents map when reference checks run, nil otherwise.
func agentsIfRefs(cfg *Config, refs bool) map[string]AgentConfig {
	if refs {
		return cfg.Agents
	}
	return nil
}

// validateTriggersWith runs the trigger check only when reference checks run.
func validateTriggersWith(cfg *Config, refs bool) error {
	if !refs {
		return nil
	}
	return validateTriggers(cfg)
}

// validateMCPServersWith is ValidateMCPServers; without refs only the server definitions
// are checked, the names that agents / projects / server.mcp bind are not.
func (c *Config) validateMCPServersWith(refs bool) error {
	if refs {
		return c.ValidateMCPServers()
	}
	for _, name := range slices.Sorted(maps.Keys(c.MCPServers)) {
		if err := validateMCPServer(name, c.MCPServers[name]); err != nil {
			return err
		}
	}
	for _, k := range slices.Sorted(maps.Keys(c.Agents)) {
		if a := c.Agents[k]; !ValidMCPFormat(a.MCPFormat) {
			return fmt.Errorf("agents.%s.mcp_format: %q is not one of %s, %s, %s", k, a.MCPFormat, MCPFormatACP, MCPFormatClaudeJSON, MCPFormatCodexConfig)
		}
	}
	return nil
}
