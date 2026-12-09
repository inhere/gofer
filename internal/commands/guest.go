package commands

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
)

// guest.go implements `gofer guest` (design 2026-12-09-guest-chat-design.md). The group has two
// sides in one command tree:
//
//	owner side    open | groups | show | get | reply | renew | rebind | reset-invite | close | rm | kick
//	visitor side  join | send | wait | ls | get | leave | view
//
// The owner side rides internal/client: the caller's token, the group's creator or root, and the
// server refuses a job credential for every one of these routes (a read included). The visitor side
// rides internal/guest/guestclient and NEVER reads gofer's configuration — a visitor has no gofer
// account, and their machine may hold no config at all. `get` is the one shared name: two operands
// is the owner form (group, file id), one operand is the visitor form (file id, --group).
//
// G033 exception, approved by the user: `guest` is a top-level command group.

const guestExitErr = 1

// guestFail is the coded failure of a guest command: gcli derives a non-zero exit only from coded
// errors.
func guestFail(format string, a ...any) error { return errorx.Failf(guestExitErr, format, a...) }

// guestOwnerOpts holds the owner-side flags. One command runs per process, so the shared fields
// (session, ttl) are reused rather than duplicated per subcommand.
var guestOwnerOpts = struct {
	session string
	title   string
	project string
	ttl     string
	reason  string
	unread  bool
	wait    int
	out     string
	yes     bool
	files   gcli.Strings
}{}

// guestVisitorOpts holds the visitor-side flags.
var guestVisitorOpts = struct {
	name    string
	remote  string
	group   string
	timeout string
	files   gcli.Strings
}{}

// NewGuestCmd builds the `guest` command group.
func NewGuestCmd() *gcli.Command {
	owner := func(c *gcli.Command) {
		bindConfigFlag(c)
		bindServerFlags(c)
	}
	return &gcli.Command{
		Name: "guest",
		Desc: cliText("cli.guest.desc"),
		Help: cliText("cli.guest.help"),
		Subs: []*gcli.Command{
			{
				Name: "open",
				Desc: cliText("cli.guest.open.desc"),
				Config: func(c *gcli.Command) {
					owner(c)
					c.StrOpt(&guestOwnerOpts.session, "session", "", "", cliText("cli.guest.open.session"))
					c.StrOpt(&guestOwnerOpts.title, "title", "", "", cliText("cli.guest.open.title"))
					c.StrOpt(&guestOwnerOpts.project, "project", "p", "", cliText("cli.guest.open.project"))
					c.StrOpt(&guestOwnerOpts.ttl, "ttl", "", "", cliText("cli.guest.open.ttl"))
				},
				Func: runGuestOpen,
			},
			{
				Name:    "groups",
				Aliases: []string{"list"},
				Desc:    cliText("cli.guest.groups.desc"),
				Config:  owner,
				Func:    runGuestGroups,
			},
			{
				Name: "show",
				Desc: cliText("cli.guest.show.desc"),
				Config: func(c *gcli.Command) {
					owner(c)
					c.AddArg("ref", cliText("cli.guest.show.ref"), true)
					c.BoolOpt(&guestOwnerOpts.unread, "unread", "", false, cliText("cli.guest.show.unread"))
					c.IntOpt(&guestOwnerOpts.wait, "wait", "", 0, cliText("cli.guest.show.wait"))
				},
				Func: runGuestShow,
			},
			{
				Name: "get",
				Desc: cliText("cli.guest.get.desc"),
				Config: func(c *gcli.Command) {
					// Shared with the visitor side: two operands is the owner form. The client
					// flags are bound here too so `-s/--token` works for the owner form.
					owner(c)
					c.AddArg("a", cliText("cli.guest.get.arg_a"), true)
					c.AddArg("b", cliText("cli.guest.get.arg_b"), false)
					c.StrOpt(&guestOwnerOpts.out, "out", "o", "", cliText("cli.guest.get.out"))
					c.StrOpt(&guestVisitorOpts.group, "group", "g", "", cliText("cli.guest.visitor.group"))
				},
				Func: runGuestGet,
			},
			{
				Name: "reply",
				Desc: cliText("cli.guest.reply.desc"),
				Config: func(c *gcli.Command) {
					owner(c)
					c.AddArg("ref", cliText("cli.guest.reply.ref"), true)
					c.AddArg("text", cliText("cli.guest.reply.text"), false)
					c.VarOpt(&guestOwnerOpts.files, "file", "f", cliText("cli.guest.reply.file"))
				},
				Func: runGuestReply,
			},
			{
				Name: "renew",
				Desc: cliText("cli.guest.renew.desc"),
				Config: func(c *gcli.Command) {
					owner(c)
					c.AddArg("group", cliText("cli.guest.group_arg"), true)
					c.StrOpt(&guestOwnerOpts.ttl, "ttl", "", "", cliText("cli.guest.renew.ttl"))
				},
				Func: runGuestRenew,
			},
			{
				Name: "rebind",
				Desc: cliText("cli.guest.rebind.desc"),
				Config: func(c *gcli.Command) {
					owner(c)
					c.AddArg("group", cliText("cli.guest.group_arg"), true)
					c.StrOpt(&guestOwnerOpts.session, "session", "", "", cliText("cli.guest.rebind.session"))
				},
				Func: runGuestRebind,
			},
			{
				Name: "reset-invite",
				Desc: cliText("cli.guest.reset_invite.desc"),
				Config: func(c *gcli.Command) {
					owner(c)
					c.AddArg("group", cliText("cli.guest.group_arg"), true)
				},
				Func: runGuestResetInvite,
			},
			{
				Name: "close",
				Desc: cliText("cli.guest.close.desc"),
				Config: func(c *gcli.Command) {
					owner(c)
					c.AddArg("group", cliText("cli.guest.group_arg"), true)
					c.StrOpt(&guestOwnerOpts.reason, "reason", "", "", cliText("cli.guest.close.reason"))
				},
				Func: runGuestClose,
			},
			{
				Name:    "rm",
				Aliases: []string{"remove", "delete"},
				Desc:    cliText("cli.guest.rm.desc"),
				Config: func(c *gcli.Command) {
					owner(c)
					c.AddArg("group", cliText("cli.guest.group_arg"), true)
					c.BoolOpt(&guestOwnerOpts.yes, "yes", "y", false, cliText("cli.guest.rm.yes"))
				},
				Func: runGuestRemove,
			},
			{
				Name: "kick",
				Desc: cliText("cli.guest.kick.desc"),
				Config: func(c *gcli.Command) {
					owner(c)
					c.AddArg("group", cliText("cli.guest.group_arg"), true)
					c.AddArg("member", cliText("cli.guest.kick.member"), true)
				},
				Func: runGuestKick,
			},

			// ---- visitor side: no gofer config, no server token ----
			{
				Name: "join",
				Desc: cliText("cli.guest.join.desc"),
				Config: func(c *gcli.Command) {
					c.AddArg("link", cliText("cli.guest.join.link"), true)
					c.StrOpt(&guestVisitorOpts.name, "name", "n", "", cliText("cli.guest.join.name"))
					c.StrOpt(&guestVisitorOpts.remote, "remote", "", "", cliText("cli.guest.join.remote"))
				},
				Func: runGuestJoin,
			},
			{
				Name: "send",
				Desc: cliText("cli.guest.send.desc"),
				Config: func(c *gcli.Command) {
					c.AddArg("text", cliText("cli.guest.send.text"), true)
					c.VarOpt(&guestVisitorOpts.files, "file", "f", cliText("cli.guest.send.file"))
					c.StrOpt(&guestVisitorOpts.group, "group", "g", "", cliText("cli.guest.visitor.group"))
				},
				Func: runGuestSend,
			},
			{
				Name: "wait",
				Desc: cliText("cli.guest.wait.desc"),
				Config: func(c *gcli.Command) {
					c.StrOpt(&guestVisitorOpts.timeout, "timeout", "", "60s", cliText("cli.guest.wait.timeout"))
					c.StrOpt(&guestVisitorOpts.group, "group", "g", "", cliText("cli.guest.visitor.group"))
				},
				Func: runGuestWait,
			},
			{
				Name: "ls",
				Desc: cliText("cli.guest.ls.desc"),
				Func: runGuestLs,
			},
			{
				Name: "leave",
				Desc: cliText("cli.guest.leave.desc"),
				Config: func(c *gcli.Command) {
					c.StrOpt(&guestVisitorOpts.group, "group", "g", "", cliText("cli.guest.visitor.group"))
				},
				Func: runGuestLeave,
			},
			{
				Name: "view",
				Desc: cliText("cli.guest.view.desc"),
				Config: func(c *gcli.Command) {
					c.StrOpt(&guestVisitorOpts.group, "group", "g", "", cliText("cli.guest.visitor.group"))
				},
				Func: runGuestView,
			},
		},
	}
}

// ---- owner side ----

// guestOwnerClient builds the client of an owner-side call. A long poll holds the request for up to
// a minute, above the client's default deadline, so a call that waits gets a client whose deadline
// clears the wait.
func guestOwnerClient(wait time.Duration) (*client.Client, error) {
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return nil, err
	}
	if wait <= 0 {
		return cli, nil
	}
	return client.NewWithTimeout(cli.BaseURL(), cli.Token(), wait+30*time.Second), nil
}

// runGuestOpen creates a group and shows the invite link exactly once.
func runGuestOpen(c *gcli.Command, _ []string) error {
	session := strings.TrimSpace(guestOwnerOpts.session)
	if session == "" {
		return guestFail("%s", cliText("cli.guest.open.err_session"))
	}
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	g, invite, warnings, err := cli.OpenGuestGroup(client.GuestOpenRequest{
		Title: strings.TrimSpace(guestOwnerOpts.title), Project: strings.TrimSpace(guestOwnerOpts.project),
		Session: session, TTL: strings.TrimSpace(guestOwnerOpts.ttl),
	})
	if err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.open.head", "id", g.ID))
	if g.Title != "" {
		c.Println(cliText("cli.guest.open.title_line", "title", g.Title))
	}
	c.Println(cliText("cli.guest.open.where", "project", dashIfEmpty(g.Project), "session", g.SessionID))
	c.Println(cliText("cli.guest.open.expires", "at", guestTime(g.ExpiresAt)))
	c.Println(cliText("cli.guest.open.invite"))
	c.Println("  " + invite)
	if len(warnings) > 0 {
		c.Println(cliText("cli.guest.open.warnings"))
		for _, w := range warnings {
			c.Println(cliText("cli.guest.open.warning_item", "text", w))
		}
	}
	c.Println(cliText("cli.guest.open.bind_hint"))
	c.Println(cliText("cli.guest.open.read_hint", "ref", g.ID))
	return nil
}

// runGuestGroups lists the caller's groups, root's all of them.
func runGuestGroups(c *gcli.Command, _ []string) error {
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	groups, err := cli.ListGuestGroups()
	if err != nil {
		return guestFail("%v", err)
	}
	if len(groups) == 0 {
		c.Println(cliText("cli.guest.groups.empty"))
		return nil
	}
	c.Println(cliText("cli.guest.groups.head"))
	for _, g := range groups {
		c.Printf("%-24s %-7s %-3d %-16s %s\n", g.ID, dashIfEmpty(g.Status), g.Members, guestTime(g.ExpiresAt), dashIfEmpty(g.Title))
	}
	return nil
}

// runGuestShow reads the conversation. `<group>` alone shows the group and its members; a member
// shows that conversation. --unread reads only what the owner side has not read yet and marks it
// read; --wait holds the call for the given seconds after showing what is already there.
func runGuestShow(c *gcli.Command, _ []string) error {
	group, member := client.GuestRef(argString(c, "ref"))
	if group == "" {
		return guestFail("%s", cliText("cli.guest.err.ref"))
	}
	if guestOwnerOpts.wait < 0 || guestOwnerOpts.wait > 50 {
		return guestFail("%s", cliText("cli.guest.err.wait", "value", guestOwnerOpts.wait))
	}
	wait := time.Duration(guestOwnerOpts.wait) * time.Second
	cli, err := guestOwnerClient(wait)
	if err != nil {
		return guestFail("%v", err)
	}
	g, members, err := cli.GetGuestGroup(group)
	if err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.show.head", "id", g.ID, "title", g.Title, "status", g.Status,
		"project", dashIfEmpty(g.Project), "session", g.SessionID, "at", guestTime(g.ExpiresAt)))
	if g.CloseReason != "" {
		c.Println(cliText("cli.guest.show.closed", "reason", g.CloseReason))
	}
	if member == "" && !guestOwnerOpts.unread && wait == 0 {
		printGuestMembers(c, members)
		return nil
	}
	if member != "" {
		if _, ok := guestMemberNamed(members, member); !ok {
			return guestFail("%s", cliText("cli.guest.err.member", "member", member))
		}
	}
	msgs, err := cli.GuestMessages(g.ID, member, 0, 0, guestOwnerOpts.unread)
	if err != nil {
		return guestFail("%v", err)
	}
	if member == "" {
		c.Println(cliText("cli.guest.show.members"))
		printGuestMembers(c, members)
	}
	printGuestMessages(c, msgs)
	if guestOwnerOpts.unread && len(msgs) > 0 {
		n, err := cli.MarkGuestRead(g.ID, member, 0)
		if err != nil {
			return guestFail("%v", err)
		}
		c.Println(cliText("cli.guest.show.marked", "count", n))
	}
	if wait > 0 {
		last := int64(0)
		if len(msgs) > 0 {
			last = msgs[len(msgs)-1].ID
		}
		more, err := cli.GuestMessages(g.ID, member, last, wait, false)
		if err != nil {
			return guestFail("%v", err)
		}
		printGuestMessages(c, more)
	}
	return nil
}

func printGuestMembers(c *gcli.Command, members []client.GuestMember) {
	if len(members) == 0 {
		c.Println(cliText("cli.guest.show.no_members"))
		return
	}
	for _, m := range members {
		c.Println(cliText("cli.guest.show.member_row", "name", m.Name, "status", m.Status,
			"unread", m.Unread, "at", guestTime(m.JoinedAt)))
	}
}

func guestMemberNamed(members []client.GuestMember, ref string) (client.GuestMember, bool) {
	for _, m := range members {
		if m.Name == ref || m.ID == ref {
			return m, true
		}
	}
	return client.GuestMember{}, false
}

func printGuestMessages(c *gcli.Command, msgs []client.GuestMessage) {
	if len(msgs) == 0 {
		c.Println(cliText("cli.guest.show.no_messages"))
		return
	}
	for _, m := range msgs {
		who := cliText("cli.guest.who_system")
		switch m.Dir {
		case "in":
			who = cliText("cli.guest.who_visitor", "name", dashIfEmpty(m.MemberName))
		case "out":
			who = cliText("cli.guest.who_owner")
		}
		c.Println(cliText("cli.guest.show.msg_line", "id", m.ID, "at", guestTime(m.At), "who", who, "text", m.Text))
		if len(m.SecretHit) > 0 {
			c.Println(cliText("cli.guest.show.msg_secret", "rules", strings.Join(m.SecretHit, ", ")))
		}
		for _, f := range m.Files {
			c.Println(cliText("cli.guest.show.msg_file", "id", f.ID, "name", f.Name, "size", humanBytes(f.Size)))
		}
	}
}

// runGuestGet is both `get <group> <file-id>` (owner) and `get <file-id> [--group <group>]`
// (visitor): two operands is the owner form.
func runGuestGet(c *gcli.Command, _ []string) error {
	a, b := strings.TrimSpace(argString(c, "a")), strings.TrimSpace(argString(c, "b"))
	if b != "" {
		return runGuestOwnerGet(c, a, b)
	}
	if a == "" {
		return guestFail("%s", cliText("cli.guest.get.err_id"))
	}
	return runGuestVisitorGet(c, a)
}

func runGuestOwnerGet(c *gcli.Command, group, fid string) error {
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	rc, name, err := cli.DownloadGuestFile(group, fid)
	if err != nil {
		return guestFail("%v", err)
	}
	defer rc.Close()
	return writeGuestDownload(c, rc, name, fid)
}

// writeGuestDownload writes rc to -o (or to the file's own name in the current directory) and
// reports where the file landed.
func writeGuestDownload(c *gcli.Command, rc io.Reader, name, fid string) error {
	dest, fromName, err := guestDownloadDest(name, fid)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return guestFail("%v", err)
		}
	}
	f, err := os.OpenFile(dest, guestDownloadFlags(fromName), 0o600)
	if err != nil {
		return guestFail("%v", err)
	}
	n, copyErr := io.Copy(f, rc)
	closeErr := f.Close()
	if copyErr != nil {
		return guestFail("%v", copyErr)
	}
	if closeErr != nil {
		return guestFail("%v", closeErr)
	}
	c.Println(cliText("cli.guest.get.saved", "name", dashIfEmpty(name), "size", humanBytes(n), "path", absPath(dest)))
	return nil
}

// guestDownloadDest picks where a download goes: -o when given, else the file's own name in the
// current directory. That name is chosen by the other side, so only its last element is used, "."
// and ".." are refused, and an existing file is never overwritten (fromName makes the caller open
// it with O_EXCL): a file named Makefile or .envrc must not replace the one in the working tree.
func guestDownloadDest(name, fid string) (dest string, fromName bool, err error) {
	if out := strings.TrimSpace(guestOwnerOpts.out); out != "" {
		return out, false, nil
	}
	base := filepath.Base(strings.TrimSpace(name))
	if strings.TrimSpace(name) == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", false, guestFail("%s", cliText("cli.guest.get.err_name", "id", fid))
	}
	if _, statErr := os.Lstat(base); statErr == nil {
		return "", false, guestFail("%s", cliText("cli.guest.get.err_exists", "path", base))
	}
	return base, true, nil
}

// guestDownloadFlags opens a download target; one named by the other side must be a new file.
func guestDownloadFlags(fromName bool) int {
	if fromName {
		return os.O_CREATE | os.O_EXCL | os.O_WRONLY
	}
	return os.O_CREATE | os.O_TRUNC | os.O_WRONLY
}

// runGuestReply answers one visitor, uploading the attachments first.
func runGuestReply(c *gcli.Command, _ []string) error {
	group, member := client.GuestRef(argString(c, "ref"))
	if group == "" || member == "" {
		return guestFail("%s", cliText("cli.guest.err.ref_member"))
	}
	text := argString(c, "text")
	if strings.TrimSpace(text) == "" && len(guestOwnerOpts.files) == 0 {
		return guestFail("%s", cliText("cli.guest.err.reply_empty"))
	}
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	ids := make([]string, 0, len(guestOwnerOpts.files))
	for _, path := range guestOwnerOpts.files {
		id, err := guestUploadFile(cli, group, member, path)
		if err != nil {
			return guestFail("%v", err)
		}
		ids = append(ids, id)
	}
	msgID, err := cli.ReplyGuest(group, member, text, ids)
	if err != nil {
		if ref := client.GuestRefusalOf(err); ref != nil && len(ref.Rules) > 0 {
			return guestFail("%s", cliText("cli.guest.reply.refused", "rules", strings.Join(ref.Rules, ", ")))
		}
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.reply.sent", "id", msgID, "member", member))
	return nil
}

// guestUploadFile stages one local file for a reply and returns its id.
func guestUploadFile(cli *client.Client, group, member, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	ref, err := cli.UploadGuestFile(group, member, filepath.Base(path), f)
	if err != nil {
		return "", err
	}
	return ref.ID, nil
}

func runGuestRenew(c *gcli.Command, _ []string) error {
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	g, err := cli.RenewGuest(argString(c, "group"), strings.TrimSpace(guestOwnerOpts.ttl))
	if err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.renew.renewed", "id", g.ID, "at", guestTime(g.ExpiresAt)))
	return nil
}

func runGuestRebind(c *gcli.Command, _ []string) error {
	session := strings.TrimSpace(guestOwnerOpts.session)
	if session == "" {
		return guestFail("%s", cliText("cli.guest.rebind.err_session"))
	}
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	g, err := cli.RebindGuest(argString(c, "group"), session)
	if err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.rebind.rebound", "id", g.ID, "session", g.SessionID))
	return nil
}

func runGuestResetInvite(c *gcli.Command, _ []string) error {
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	invite, err := cli.ResetGuestInvite(argString(c, "group"))
	if err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.reset_invite.done"))
	c.Println("  " + invite)
	return nil
}

func runGuestClose(c *gcli.Command, _ []string) error {
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	group := argString(c, "group")
	if _, err := cli.CloseGuest(group, strings.TrimSpace(guestOwnerOpts.reason)); err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.close.done", "id", group))
	return nil
}

func runGuestRemove(c *gcli.Command, _ []string) error {
	group := argString(c, "group")
	if !guestOwnerOpts.yes {
		return guestFail("%s", cliText("cli.guest.rm.confirm", "id", group))
	}
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	if err := cli.DeleteGuest(group); err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.rm.done", "id", group))
	return nil
}

func runGuestKick(c *gcli.Command, _ []string) error {
	member := strings.TrimSpace(argString(c, "member"))
	if member == "" {
		return guestFail("%s", cliText("cli.guest.kick.err_member"))
	}
	cli, err := guestOwnerClient(0)
	if err != nil {
		return guestFail("%v", err)
	}
	name, err := cli.KickGuestMember(argString(c, "group"), member)
	if err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.kick.done", "name", name))
	return nil
}

// guestTime renders a unix second count for the CLI ("-" when unset).
func guestTime(ts int64) string {
	if ts <= 0 {
		return "-"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04")
}

// absPath is the path a download was written to, for the confirmation line.
func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}
