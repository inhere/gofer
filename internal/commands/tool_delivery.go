package commands

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
)

// tool_delivery.go implements `gofer tool delivery <id> [--json]` (G033, GitHub #51):
// read-only status lookup of one outbound notification delivery (job, session, or work)
// by its GOFER_DELIVERY_ID, without returning the message body.

var toolDeliveryOpts = struct {
	jsonOut bool
}{}

// NewToolDeliveryCmd builds `gofer tool delivery <id>` (registered by NewToolCmd).
func NewToolDeliveryCmd() *gcli.Command {
	return &gcli.Command{
		Name: "delivery",
		Desc: cliText("cli.tool.delivery.desc"),
		Help: cliText("cli.tool.delivery.help"),
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			bindServerFlags(c)
			c.BoolOpt(&toolDeliveryOpts.jsonOut, "json", "", false, cliText("cli.tool.delivery.json_flag"))
			c.AddArg("id", cliText("cli.tool.delivery.id_arg"), true)
		},
		Func: runToolDelivery,
	}
}

func runToolDelivery(c *gcli.Command, args []string) error {
	rawID := strings.TrimSpace(toolArg(c, args, 0, "id"))
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		return toolFail("%s", cliText("cli.tool.delivery.invalid_id", "id", rawID))
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return toolFail("%v", err)
	}
	view, err := cli.GetDelivery(id)
	if err != nil {
		return toolFail("%v", err)
	}
	if toolDeliveryOpts.jsonOut {
		raw, err := json.MarshalIndent(view, "", "  ")
		if err != nil {
			return toolFail("%v", err)
		}
		c.Println(string(raw))
		return nil
	}
	printDeliveryStatus(c, view)
	return nil
}

func printDeliveryStatus(c *gcli.Command, d client.DeliveryStatus) {
	c.Printf("%s: %d\n", cliText("cli.tool.delivery.field_id"), d.ID)
	c.Printf("%s: %s\n", cliText("cli.tool.delivery.field_status"), d.Status)
	if d.EventType != "" {
		c.Printf("%s: %s\n", cliText("cli.tool.delivery.field_event"), d.EventType)
	}
	if d.JobID != "" {
		c.Printf("%s: %s\n", cliText("cli.tool.delivery.field_job"), d.JobID)
	}
	c.Printf("%s: %s\n", cliText("cli.tool.delivery.field_target"), d.Target)
	c.Printf("%s: %d\n", cliText("cli.tool.delivery.field_attempts"), d.Attempts)
	if d.NextRetryAt > 0 {
		c.Printf("%s: %s\n", cliText("cli.tool.delivery.field_next_retry"), formatDeliveryUnix(d.NextRetryAt))
	}
	if d.LastError != "" {
		c.Printf("%s: %s\n", cliText("cli.tool.delivery.field_last_error"), d.LastError)
	}
	if d.UpdatedAt > 0 {
		c.Printf("%s: %s\n", cliText("cli.tool.delivery.field_updated"), formatDeliveryUnix(d.UpdatedAt))
	}
}

func formatDeliveryUnix(ts int64) string {
	return time.Unix(ts, 0).UTC().Format(time.RFC3339)
}
