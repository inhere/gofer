package commands

import (
	"fmt"
	"strings"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
)

// `gofer thread` (design 2026-11-30 closed-loop backbone §4): the external threads a
// trigger with a `thread:` block queues its events on — one per conversation / PR, with
// the owner that takes its batches. Read-only: the scheduler owns every write, so the
// commands here only read GET /v1/threads and GET /v1/threads/{id}.

type threadListFlags struct {
	project, owner, state, source string
	limit                         int
	asJSON                        bool
}

type threadShowFlags struct {
	events int
	asJSON bool
}

var threadListOpts threadListFlags

var threadShowOpts threadShowFlags

// NewThreadCmd builds the `thread` command group.
func NewThreadCmd() *gcli.Command {
	return &gcli.Command{
		Name: "thread",
		Desc: cliText("cli.thread.desc"),
		Subs: []*gcli.Command{
			{
				Name:    "ls",
				Aliases: []string{"list"},
				Desc:    cliText("cli.thread.ls.desc"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&threadListOpts.project, "project", "p", "", cliText("cli.thread.flag.project"))
					c.StrOpt(&threadListOpts.owner, "owner", "", "", cliText("cli.thread.flag.owner"))
					c.StrOpt(&threadListOpts.state, "state", "", "", cliText("cli.thread.flag.state"))
					c.StrOpt(&threadListOpts.source, "source", "", "", cliText("cli.thread.flag.source"))
					c.IntOpt(&threadListOpts.limit, "limit", "", 0, cliText("cli.thread.flag.limit"))
					c.BoolOpt(&threadListOpts.asJSON, "json", "", false, cliText("cli.thread.flag.json"))
				},
				Func: runThreadList,
			},
			{
				Name: "show",
				Desc: cliText("cli.thread.show.desc"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", cliText("cli.thread.arg.id"), true)
					c.IntOpt(&threadShowOpts.events, "events", "", 0, cliText("cli.thread.flag.events"))
					c.BoolOpt(&threadShowOpts.asJSON, "json", "", false, cliText("cli.thread.flag.json"))
				},
				Func: runThreadShow,
			},
		},
	}
}

func threadClient() (*client.Client, error) {
	return newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
}

func runThreadList(c *gcli.Command, _ []string) error {
	cli, err := threadClient()
	if err != nil {
		return err
	}
	list, err := cli.ListThreads(client.ThreadListOpts{
		Project: threadListOpts.project, Owner: threadListOpts.owner,
		State: threadListOpts.state, Source: threadListOpts.source, Limit: threadListOpts.limit,
	})
	if err != nil {
		return err
	}
	if threadListOpts.asJSON {
		return workPrintJSON(c, list)
	}
	if len(list) == 0 {
		c.Println(cliText("cli.thread.ls.empty"))
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-16s %-16s %-26s %-7s %-14s %-10s %s\n", "ID", "SOURCE", "KEY", "STATE", "OWNER", "LAST EVENT", "WORK ITEM")
	for _, x := range list {
		fmt.Fprintf(&b, "%-16s %-16s %-26s %-7s %-14s %-10s %s\n",
			x.ID, oneLine(x.Source, 16), oneLine(x.ExternalKey, 24), x.State, dash(x.Owner),
			ago(x.LastEventAt), dash(x.WorkItemID))
	}
	c.Print(b.String())
	return nil
}

func runThreadShow(c *gcli.Command, _ []string) error {
	cli, err := threadClient()
	if err != nil {
		return err
	}
	id := strings.TrimSpace(c.Arg("id").String())
	d, err := cli.GetThread(id, threadShowOpts.events)
	if err != nil {
		if client.StatusOf(err) == 404 {
			return fmt.Errorf("%s\n  list the threads with `gofer thread ls`", cliText("cli.thread.not_found", "id", id))
		}
		return err
	}
	if threadShowOpts.asJSON {
		return workPrintJSON(c, d)
	}
	th := d.Thread
	c.Printf("%-14s %s\n", cliText("cli.thread.field.id")+":", th.ID)
	c.Printf("%-14s %s\n", cliText("cli.thread.field.source")+":", dash(th.Source))
	c.Printf("%-14s %s\n", cliText("cli.thread.field.key")+":", dash(th.ExternalKey))
	c.Printf("%-14s %s\n", cliText("cli.thread.field.project")+":", dash(th.ProjectKey))
	c.Printf("%-14s %s\n", cliText("cli.thread.field.state")+":", th.State)
	c.Printf("%-14s %s\n", cliText("cli.thread.field.owner")+":", dash(th.Owner))
	c.Printf("%-14s %s\n", cliText("cli.thread.field.work_item")+":", dash(d.WorkItemID))
	for _, row := range [][2]string{
		{cliText("cli.thread.field.created"), fmtServerTime(th.CreatedAt)},
		{cliText("cli.thread.field.last_event"), fmtServerTime(th.LastEventAt)},
		{cliText("cli.thread.field.last_dispatch"), fmtServerTime(th.LastDispatchAt)},
		{cliText("cli.thread.field.dispatches"), fmt.Sprint(th.DispatchCount)},
	} {
		c.Printf("%-14s %s\n", row[0]+":", row[1])
	}
	if th.ReplyTarget != "" {
		c.Printf("%-14s %s\n", cliText("cli.thread.field.reply_target")+":", th.ReplyTarget)
	}
	if th.LimitedAt > 0 {
		// The daily dispatch limit holds events back: they stay pending until a claim
		// succeeds again.
		c.Printf("%-14s %s\n", cliText("cli.thread.field.limited")+":",
			cliText("cli.thread.limited", "at", fmtServerTime(th.LimitedAt)))
	}
	printThreadEvents(c, d.Events)
	return nil
}

// printThreadEvents prints the events the server returned, oldest first.
func printThreadEvents(c *gcli.Command, evs []client.ThreadEvent) {
	if len(evs) == 0 {
		c.Printf("\n%s\n", cliText("cli.thread.events.empty"))
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n%s\n", cliText("cli.thread.events.head", "n", len(evs)))
	fmt.Fprintf(&b, "  %-6s %-11s %-6s %-34s %s\n", "SEQ", "STATE", "BATCH", "TIME", "SUMMARY")
	for _, e := range evs {
		batch := "-"
		if e.Batch > 0 {
			batch = fmt.Sprint(e.Batch)
		}
		fmt.Fprintf(&b, "  %-6d %-11s %-6s %-34s %s\n",
			e.Seq, e.State, batch, fmtServerTime(e.CreatedAt), oneLine(e.Summary, 80))
	}
	c.Print(b.String())
}
