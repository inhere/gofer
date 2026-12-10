package commands

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/guest"
	"github.com/inhere/gofer/internal/guest/guestclient"
	"github.com/inhere/gofer/internal/procattr"
)

// guest_visitor.go is the visitor side of `gofer guest` (join|send|wait|ls|get|leave|view). Every
// one of these rides internal/guest/guestclient and reads NO gofer configuration: a visitor is not a
// gofer user, holds no server token, and the machine may have no config at all. The group's state
// (member token, read position) lives in one file per group under the user's config directory.
//
// GOFER_GUEST_STATE_DIR moves that directory (a portable install, a test).

// guestStateDirEnv overrides where the visitor's state files live.
const guestStateDirEnv = "GOFER_GUEST_STATE_DIR"

// guestVisitorClient builds the visitor client. It never touches the gofer config or the server
// flags, so these commands work on a machine that has neither.
func guestVisitorClient() *guestclient.Client {
	return guestclient.New(guestclient.Options{Dir: strings.TrimSpace(os.Getenv(guestStateDirEnv))})
}

// guestVisitorSession opens the joined group named by --group (or the only one).
func guestVisitorSession(group string) (*guestclient.Session, error) {
	sess, err := guestVisitorClient().Open(strings.TrimSpace(group))
	if err != nil {
		return nil, err
	}
	return sess, nil
}

// guestVisitorContext bounds one visitor call: a send or a download may legitimately take a while,
// a wedged server must not hang the command.
func guestVisitorContext(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// runGuestJoin trades the link's invite token for a member token and remembers the group.
func runGuestJoin(c *gcli.Command, _ []string) error {
	link := strings.TrimSpace(argString(c, "link"))
	if link == "" {
		return guestFail("%s", cliText("cli.guest.join.err_link"))
	}
	name := strings.TrimSpace(guestVisitorOpts.name)
	if name == "" {
		host, err := os.Hostname()
		if err != nil || strings.TrimSpace(host) == "" {
			host = "guest"
		}
		// The server accepts only [A-Za-z0-9._-]{1,32} and refuses a reserved name; a hostname
		// such as `build-01.local` or `PC-42` needs the same cleaning the server would apply.
		name = guest.SanitizeName(host)
	}
	ctx, cancel := guestVisitorContext(60 * time.Second)
	defer cancel()
	st, err := guestclient.New(guestclient.Options{
		Dir: strings.TrimSpace(os.Getenv(guestStateDirEnv)), Remote: strings.TrimSpace(guestVisitorOpts.remote),
	}).Join(ctx, link, name)
	if err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.join.joined", "title", dashIfEmpty(st.Title), "name", st.Name, "group", st.Group))
	c.Println(cliText("cli.guest.join.expires", "at", guestTime(st.ExpiresAt)))
	// The page link carries a one-time view ticket, not the member token; failing to get one
	// does not undo the join.
	if sess, err := guestVisitorSession(st.Group); err == nil {
		if u, err := sess.ViewURL(ctx); err == nil {
			c.Println(cliText("cli.guest.join.page", "url", u))
		}
	}
	c.Println(cliText("cli.guest.join.next"))
	return nil
}

// runGuestSend posts one message, uploading the attachments first.
func runGuestSend(c *gcli.Command, _ []string) error {
	text := argString(c, "text")
	if strings.TrimSpace(text) == "" {
		return guestFail("%s", cliText("cli.guest.send.err_text"))
	}
	sess, err := guestVisitorSession(guestVisitorOpts.group)
	if err != nil {
		return guestFail("%v", err)
	}
	ctx, cancel := guestVisitorContext(5 * time.Minute)
	defer cancel()
	id, err := sess.Send(ctx, text, guestVisitorOpts.files)
	if err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.send.sent", "id", id, "group", sess.State().Group))
	return nil
}

// runGuestWait blocks until the owner side writes, and prints those messages.
func runGuestWait(c *gcli.Command, _ []string) error {
	timeout, err := time.ParseDuration(strings.TrimSpace(guestVisitorOpts.timeout))
	if err != nil || timeout <= 0 {
		return guestFail("%s", cliText("cli.guest.wait.err_timeout", "value", guestVisitorOpts.timeout))
	}
	sess, err := guestVisitorSession(guestVisitorOpts.group)
	if err != nil {
		return guestFail("%v", err)
	}
	ctx, cancel := guestVisitorContext(timeout + 30*time.Second)
	defer cancel()
	msgs, err := sess.Wait(ctx, timeout)
	if err != nil {
		return guestFail("%v", err)
	}
	if len(msgs) == 0 {
		c.Println(cliText("cli.guest.wait.none", "group", sess.State().Group))
		return nil
	}
	printGuestVisitorMessages(c, msgs)
	return nil
}

// runGuestLs lists the groups joined on this machine. It reads the visitor's own state files and
// nothing else — no gofer config, no server call — so it answers on any machine.
func runGuestLs(c *gcli.Command, _ []string) error {
	states, err := guestVisitorClient().States()
	if err != nil {
		return guestFail("%v", err)
	}
	if len(states) == 0 {
		c.Println(cliText("cli.guest.ls.empty"))
		return nil
	}
	c.Println(cliText("cli.guest.ls.head"))
	for _, st := range states {
		c.Printf("%-24s %-16s %-16s %s\n", st.Group, st.Name, guestTime(st.ExpiresAt), dashIfEmpty(st.Title))
	}
	return nil
}

func runGuestVisitorGet(c *gcli.Command, fid string) error {
	sess, err := guestVisitorSession(guestVisitorOpts.group)
	if err != nil {
		return guestFail("%v", err)
	}
	ctx, cancel := guestVisitorContext(5 * time.Minute)
	defer cancel()
	tmp, err := os.CreateTemp("", "gofer-guest-*.part")
	if err != nil {
		return guestFail("%v", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	name, err := sess.Get(ctx, fid, tmp)
	closeErr := tmp.Close()
	if err != nil {
		return guestFail("%v", err)
	}
	if closeErr != nil {
		return guestFail("%v", closeErr)
	}
	if strings.TrimSpace(name) == "" {
		name = fid
	}
	dest, fromName, err := guestDownloadDest(name, fid)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return guestFail("%v", err)
		}
	}
	size, err := moveDownloadedFile(tmpName, dest, fromName)
	if err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.get.saved", "name", dashIfEmpty(name), "size", humanBytes(size), "path", absPath(dest)))
	return nil
}

// moveDownloadedFile puts a finished download at dest, preferring a rename and falling back to a
// copy when the two live on different volumes. A target named by the other side (excl) is never
// replaced: rename would overwrite it, so it is always created afresh with O_EXCL.
func moveDownloadedFile(src, dest string, excl bool) (int64, error) {
	if !excl {
		if err := os.Rename(src, dest); err == nil {
			st, statErr := os.Stat(dest)
			if statErr != nil {
				return 0, statErr
			}
			return st.Size(), nil
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, guestDownloadFlags(excl), 0o600)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return n, copyErr
	}
	if closeErr != nil {
		return n, closeErr
	}
	return n, nil
}

func runGuestLeave(c *gcli.Command, _ []string) error {
	sess, err := guestVisitorSession(guestVisitorOpts.group)
	if err != nil {
		return guestFail("%v", err)
	}
	ctx, cancel := guestVisitorContext(60 * time.Second)
	defer cancel()
	group := sess.State().Group
	if err := sess.Leave(ctx); err != nil {
		return guestFail("%v", err)
	}
	c.Println(cliText("cli.guest.leave.left", "group", group))
	return nil
}

// runGuestView opens the visitor page of this group. The page address carries a 60 second one-time
// ticket, never the member token; a machine with no browser prints the address instead.
func runGuestView(c *gcli.Command, _ []string) error {
	sess, err := guestVisitorSession(guestVisitorOpts.group)
	if err != nil {
		return guestFail("%v", err)
	}
	ctx, cancel := guestVisitorContext(60 * time.Second)
	defer cancel()
	u, err := sess.ViewURL(ctx)
	if err != nil {
		return guestFail("%v", err)
	}
	if err := openBrowser(u); err != nil {
		c.Println(cliText("cli.guest.view.no_browser", "err", err))
	}
	c.Println(cliText("cli.guest.view.url", "url", u))
	return nil
}

// openBrowser hands the address to the desktop's browser. The process is started and left to run:
// the command returns while the page opens.
func openBrowser(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	procattr.Background(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// printGuestVisitorMessages renders the messages a waiting visitor received.
func printGuestVisitorMessages(c *gcli.Command, msgs []guestclient.Message) {
	for _, m := range msgs {
		// The visitor's view: its own messages are "you", the group owner's are "host". The owner
		// labels (who_owner = "you") are the other side's perspective and must not be reused here.
		var who string
		switch m.Dir {
		case "in":
			who = cliText("cli.guest.who_self")
		case "out":
			who = cliText("cli.guest.who_host")
		default:
			who = cliText("cli.guest.who_system")
		}
		c.Println(cliText("cli.guest.show.msg_line", "id", m.ID, "at", guestTime(m.At), "who", who, "text", m.Text))
		for _, f := range m.Files {
			c.Println(cliText("cli.guest.show.msg_file", "id", f.ID, "name", f.Name, "size", humanBytes(f.Size)))
		}
	}
}
