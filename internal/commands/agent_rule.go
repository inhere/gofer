package commands

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/client"
)

// agentRuleOpts holds the flags shared by the `agent rule` subcommands. The sub-group
// lives under `agent` (design §一.1: no new top-level command, G033) — a rule is what
// an agent must obey, so it is found where the agents are.
var agentRuleOpts = struct {
	file string
}{}

// newAgentRuleCmd builds the `agent rule` group: ls/show/set/rm over the JOB-06①
// library (`<config-dir>/rules/<name>.md` + its index).
//
// Dual mode, exactly like `agent skill`: a client node — or any box with no local
// server config of its own, such as the worker/container this sub-group is used from —
// goes over HTTP to the server that owns the library, so one box can manage a fleet's
// rules; --local opens the library here instead.
func newAgentRuleCmd() *gcli.Command {
	bindRuleConn := func(c *gcli.Command) {
		bindConfigFlag(c)
		bindServerFlags(c)
	}
	return &gcli.Command{
		Name: "rule",
		Desc: "Manage the server-side MANDATORY rule library (list/show/set/rm)",
		Subs: []*gcli.Command{
			{
				Name:    "list",
				Desc:    "List rules with their size, sha256 prefix and description",
				Aliases: []string{"ls"},
				Config:  bindRuleConn,
				Func:    runAgentRuleList,
			},
			{
				Name: "show",
				Desc: "Show one rule: metadata and its text",
				Config: func(c *gcli.Command) {
					bindRuleConn(c)
					c.AddArg("name", "rule name", true)
				},
				Func: runAgentRuleShow,
			},
			{
				Name: "set",
				Desc: "Create or replace a rule from a markdown file",
				Config: func(c *gcli.Command) {
					bindRuleConn(c)
					c.AddArg("name", "rule name (lower-case letters, digits and '-')", true)
					c.StrOpt(&agentRuleOpts.file, "file", "f", "", "read the rule text from this file ('-' = stdin)")
				},
				Func: runAgentRuleSet,
			},
			{
				Name:    "rm",
				Desc:    "Delete a rule from the library",
				Aliases: []string{"remove"},
				Config: func(c *gcli.Command) {
					bindRuleConn(c)
					c.AddArg("name", "rule name", true)
				},
				Func: runAgentRuleRemove,
			},
		},
	}
}

// agentRuleRemote is where every rule command goes: the server that owns the library
// (config-into-db D4), see agentSkillRemote.
func agentRuleRemote() serverAPIChoice { return serverOnlyChoice() }

// runAgentRuleList lists the library's entries, one line each.
func runAgentRuleList(c *gcli.Command, _ []string) error {
	ch := agentRuleRemote()
	cli, err := ch.client()
	if err != nil {
		return err
	}
	list, err := cli.RuleList()
	if err != nil {
		return ch.wrap(err)
	}
	if len(list) == 0 {
		c.Println("(no rules)")
		return nil
	}
	for _, r := range list {
		c.Printf("%-24s %-9s %-12s %s\n", r.Name, humanBytes(r.Size), shortSkillVersion(r.SHA256), orDash(r.Description))
	}
	return nil
}

// runAgentRuleShow prints one rule: metadata plus the stored text.
func runAgentRuleShow(c *gcli.Command, args []string) error {
	name := toolArg(c, args, 0, "name")
	if name == "" {
		return fmt.Errorf("agent rule show requires a <name> argument")
	}
	ch := agentRuleRemote()
	cli, err := ch.client()
	if err != nil {
		return err
	}
	view, err := cli.RuleShow(name)
	if err != nil {
		return ch.wrap(err)
	}
	printRuleView(c, view)
	return nil
}

// printRuleView renders `rule show`.
func printRuleView(c *gcli.Command, v client.RuleView) {
	c.Printf("name:          %s\n", v.Name)
	c.Printf("description:   %s\n", orDash(v.Description))
	c.Printf("size:          %s\n", humanBytes(v.Size))
	c.Printf("sha256:        %s\n", orDash(v.SHA256))
	c.Printf("updated_at:    %s\n", fmtServerTime(v.UpdatedAt))
	c.Printf("updated_by:    %s\n", orDash(v.UpdatedBy))
	c.Println("--- content ---")
	if strings.TrimSpace(v.Content) == "" {
		c.Println("(no content)")
		return
	}
	c.Println(strings.TrimRight(v.Content, "\n"))
}

// runAgentRuleSet creates or replaces one rule from -f/--file ('-' reads stdin).
func runAgentRuleSet(c *gcli.Command, args []string) error {
	name := toolArg(c, args, 0, "name")
	if name == "" {
		return fmt.Errorf("agent rule set requires a <name> argument")
	}
	src := strings.TrimSpace(agentRuleOpts.file)
	if src == "" {
		return fmt.Errorf("agent rule set requires -f/--file (the rule text; '-' reads stdin)")
	}
	var (
		content []byte
		err     error
	)
	if src == "-" {
		content, err = io.ReadAll(os.Stdin)
	} else {
		content, err = os.ReadFile(src)
	}
	if err != nil {
		return fmt.Errorf("read rule source %s: %w", src, err)
	}
	if len(strings.TrimSpace(string(content))) == 0 {
		return fmt.Errorf("rule source %s is empty", src)
	}

	ch := agentRuleRemote()
	cli, cerr := ch.client()
	if cerr != nil {
		return cerr
	}
	r, serr := cli.RuleSet(name, content)
	if serr != nil {
		return ch.wrap(serr)
	}
	c.Printf("wrote rule %s (%s, sha256 %s)\n", r.Name, humanBytes(r.Size), shortSkillVersion(r.SHA256))
	return nil
}

// runAgentRuleRemove deletes a rule and its file.
func runAgentRuleRemove(c *gcli.Command, args []string) error {
	name := toolArg(c, args, 0, "name")
	if name == "" {
		return fmt.Errorf("agent rule rm requires a <name> argument")
	}
	ch := agentRuleRemote()
	cli, err := ch.client()
	if err != nil {
		return err
	}
	if err := cli.RuleRemove(name); err != nil {
		return ch.wrap(err)
	}
	c.Printf("removed rule %s\n", name)
	return nil
}
