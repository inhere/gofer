package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inhere/gofer/internal/acp/acptest"
	"github.com/inhere/gofer/internal/changelog"
	"github.com/inhere/gofer/internal/tracker"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "missing command")
		os.Exit(2)
	}
	if os.Args[1] == "-p" && os.Getenv("GOFER_TEST_STREAM_JSON") == "1" {
		scanner := bufio.NewScanner(os.Stdin)
		n := 0
		for scanner.Scan() {
			n++
			result := "已发送"
			if name := os.Getenv("GOFER_TEST_STREAM_JSON_ENV"); name != "" {
				result = name + "=" + os.Getenv(name)
			}
			emitSendTurn("probe-target", result, fmt.Sprintf("tu_send_%d", n))
		}
		return
	}
	if os.Args[1] == "-p" && os.Getenv("GOFER_TEST_STREAM_JSON_PEER") != "" {
		// Resident-messenger stand-in for a target that answers with SendMessage
		// (gofer-6er0). Every request gets an init frame + "已发送#<n>". After the
		// first one, the reply arrives the way Claude Code 2.1.296 runs it: the peer
		// message is written to this process's transcript (GOFER_TEST_STREAM_JSON_PEER),
		// then an unsolicited turn bracketed by command_lifecycle started/completed
		// whose result is the model's retelling.
		transcript := os.Getenv("GOFER_TEST_STREAM_JSON_PEER")
		init := fmt.Sprintf(`{"type":"system","subtype":"init","session_id":"peer-sid","cwd":%q}`, os.Getenv("GOFER_TEST_STREAM_JSON_PEER_CWD"))
		scanner := bufio.NewScanner(os.Stdin)
		n := 0
		for scanner.Scan() {
			n++
			fmt.Println(init)
			emitSendTurn("probe-target", fmt.Sprintf("已发送#%d", n), fmt.Sprintf("tu_peer_%d", n))
			if n != 1 {
				continue
			}
			must(os.MkdirAll(filepath.Dir(transcript), 0o755))
			entry, _ := json.Marshal(map[string]any{"type": "user", "timestamp": "2026-10-10T10:00:00.000Z", "isMeta": true,
				"message": map[string]any{"role": "user", "content": "Another Claude session sent a message: ..."},
				"origin": map[string]any{"kind": "peer", "from": "uds:/tmp/cc-socks/42.sock", "name": "target-1", "msg_id": "m1",
					"body": "pong: 原文 #1\n第二行"}})
			f, err := os.OpenFile(transcript, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			must(err)
			_, err = f.Write(append(entry, '\n'))
			must(err)
			must(f.Close())
			fmt.Println(`{"type":"command_lifecycle","command_uuid":"c1","state":"started"}`)
			fmt.Println(init)
			fmt.Println(`{"type":"assistant","message":{"content":[{"type":"text","text":"target-1 回复说 pong"}]}}`)
			fmt.Println(`{"type":"result","result":"target-1 回复说 pong","is_error":false}`)
			fmt.Println(`{"type":"command_lifecycle","command_uuid":"c1","state":"completed"}`)
		}
		return
	}
	if os.Args[1] == "-p" && os.Getenv("GOFER_TEST_STREAM_JSON_AGENTS") == "1" {
		// Resident-messenger stand-in for ListAgents: each request emits the frames a
		// real turn produces — an assistant tool_use, the user tool_result carrying the
		// plain-text listing, then the (code-fenced, model-retold) result frame — and a
		// stderr line so tests can read the stderr tail.
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			fmt.Fprintln(os.Stderr, "fake-stderr: request received")
			fmt.Println(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu1","name":"ListAgents","input":{}}]}}`)
			listing := "This session is msgr [aaaaaa] — the name other sessions use to message it.\n\nPeer sessions (2):\n  proj-a [dc779b]  ·  interactive  ·  idle  ·  started 3d ago\n  proj-b [e7bd68]  ·  interactive  ·  busy  ·  started 32m ago"
			b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": listing}}}})
			fmt.Println(string(b))
			fmt.Println(`{"type":"result","result":"` + "```" + `\nretold\n` + "```" + `","is_error":false}`)
		}
		return
	}
	if os.Args[1] == "-p" && os.Getenv("GOFER_TEST_STREAM_JSON_ENV") != "" {
		name := os.Getenv("GOFER_TEST_STREAM_JSON_ENV")
		emitSendTurn("probe-target", name+"="+os.Getenv(name), "tu_env_1")
		return
	}
	switch os.Args[1] {
	case "version":
		// version: prints a fixed one-line version, like `<cli> --version`.
		fmt.Println("testcmd 1.2.3")
	case "exit":
		code, _ := strconv.Atoi(arg(2))
		os.Exit(code)
	case "hook-capture":
		// hook-capture <path> [NAME...]: an event-hook stand-in. Writes a JSON record of
		// what the hook was given — stdin, cwd and the named env variables (absent ones
		// omitted, so presence is testable) — to <path>.
		in, err := io.ReadAll(os.Stdin)
		must(err)
		wd, _ := os.Getwd()
		env := map[string]string{}
		for _, name := range os.Args[3:] {
			if v, ok := os.LookupEnv(name); ok {
				env[name] = v
			}
		}
		b, err := json.Marshal(map[string]any{"stdin": string(in), "cwd": wd, "env": env})
		must(err)
		must(os.WriteFile(arg(2), b, 0o644))
	case "decide":
		// decide <answer> [<path>]: a decision-hook stand-in. Prints <answer> on stdout
		// and, with <path>, saves the stdin it was given there (the protocol input).
		in, err := io.ReadAll(os.Stdin)
		must(err)
		if len(os.Args) > 3 {
			must(os.WriteFile(os.Args[3], in, 0o644))
		}
		fmt.Print(arg(2))
	case "wait-file":
		// wait-file <path> <max>: exit 0 as soon as <path> exists, 1 after <max>. A test
		// uses it to prove two things ran CONCURRENTLY: the other side creates the file.
		d, err := time.ParseDuration(arg(3))
		if err != nil {
			fatal(err)
		}
		deadline := time.Now().Add(d)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(arg(2)); err == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		fmt.Fprintln(os.Stderr, "wait-file: timed out")
		os.Exit(1)
	case "wait-file-exit":
		// wait-file-exit <path> <max> <code> [text]: wait-file, then exit with code (and
		// optionally print text to stderr). A test uses it to register what it needs on a
		// RUNNING job and only then decide how that job ends.
		d, err := time.ParseDuration(arg(3))
		if err != nil {
			fatal(err)
		}
		deadline := time.Now().Add(d)
		for time.Now().Before(deadline) {
			if _, serr := os.Stat(arg(2)); serr == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		code, _ := strconv.Atoi(arg(4))
		if len(os.Args) > 5 && os.Args[5] != "" {
			fmt.Fprintln(os.Stderr, os.Args[5])
		}
		os.Exit(code)
	case "stderr-exit":
		// stderr-exit <code> <text>: print text to stderr, exit with code — a
		// stand-in for an agent CLI dying with a provider error.
		code, _ := strconv.Atoi(arg(2))
		fmt.Fprintln(os.Stderr, arg(3))
		os.Exit(code)
	case "prompt-capture":
		// prompt-capture <file> <answer> <prompt>: write the prompt to <file> and print the
		// answer on stdout — a stand-in for a one-shot model call whose input a test inspects.
		must(os.WriteFile(arg(2), []byte(arg(4)), 0o644))
		fmt.Print(arg(3))
	case "stream-json-fake":
		// A tiny resident-messenger stand-in: accept one or more NDJSON requests
		// and return a Claude-shaped result for each. Tests use it to prove the
		// worker keeps one process and routes each dispatch through stdin.
		scanner := bufio.NewScanner(os.Stdin)
		n := 0
		for scanner.Scan() {
			n++
			emitSendTurn("probe-target", "已发送", fmt.Sprintf("tu_fake_%d", n))
		}
	case "sleep":
		d, err := time.ParseDuration(arg(2))
		if err != nil {
			fatal(err)
		}
		time.Sleep(d)
	case "env-cwd":
		fmt.Println(os.Getenv("DAB_TEST_VAR"))
		wd, _ := os.Getwd()
		fmt.Println(wd)
	case "env-print":
		// env-print <NAME>...: print NAME=<value> for each requested variable, in the
		// order asked (an unset one prints NAME= with an empty value). It is what the
		// SEC-01 tests read to prove which variables a spawned child actually
		// inherited — the question is about PRESENCE, so the empty form must be
		// distinguishable from a missing line. env-print-err is the same on stderr,
		// for a child whose stdout is a protocol channel (acp).
		for _, name := range os.Args[2:] {
			fmt.Printf("%s=%s\n", name, os.Getenv(name))
		}
	case "fake-ndjson-agent":
		// fake-ndjson-agent <NAME,NAME...> [ignored...]: a stand-in cli-agent that
		// speaks an NDJSON stream (session row, noise, a result row) whose final answer
		// reports the requested env variables, so tests can prove both the output
		// projection and which environment a (resumed) run received.
		var parts []string
		for _, name := range strings.Split(arg(2), ",") {
			if name != "" {
				parts = append(parts, name+"="+os.Getenv(name))
			}
		}
		fmt.Println(`{"type":"session","id":"fake-sess-1"}`)
		fmt.Println(`{"type":"message_update","delta":"noise"}`)
		b, _ := json.Marshal(map[string]any{"type": "result", "result": "final:" + strings.Join(parts, ";")})
		fmt.Println(string(b))
	case "fake-deliver":
		// fake-deliver <exit-code> <record-file> [argv...]: a stand-in for an agent's
		// deliver_command. It records its argv and whatever arrives on stdin into the
		// record file, then exits with the given code (stderr carries a reason for a
		// non-zero one) — 0 = delivered, 3 = no live process, other = failure.
		code, _ := strconv.Atoi(arg(2))
		in, _ := io.ReadAll(os.Stdin)
		rec := "argv=" + strings.Join(os.Args[4:], "\x1f") + "\nstdin=" + string(in)
		must(os.WriteFile(arg(3), []byte(rec), 0o644))
		if code != 0 && code != 3 {
			fmt.Fprintln(os.Stderr, "fake deliver failed")
		}
		os.Exit(code)
	case "env-print-err":
		for _, name := range os.Args[2:] {
			fmt.Fprintf(os.Stderr, "%s=%s\n", name, os.Getenv(name))
		}
	case "write-result-artifact":
		resultDir := mustEnv("GOFER_RESULT_DIR")
		must(os.MkdirAll(filepath.Join(resultDir, "artifacts"), 0o755))
		must(os.WriteFile(filepath.Join(resultDir, "result.json"), []byte(`{"ok":true}`), 0o644))
		must(os.WriteFile(filepath.Join(resultDir, "artifacts", "out.txt"), []byte("hi"), 0o644))
	case "write-role-result":
		role := os.Getenv("GOFER_AGENT_ROLE")
		must(os.WriteFile(filepath.Join(mustEnv("GOFER_RESULT_DIR"), "result.json"), []byte(fmt.Sprintf(`{"role":"%s"}`, role)), 0o644))
	case "stdout-bytes":
		pattern := arg(2)
		n, _ := strconv.Atoi(arg(3))
		var b strings.Builder
		for b.Len() < n {
			b.WriteString(pattern)
		}
		fmt.Print(b.String()[:n])
	case "stdout-lines":
		prefix := arg(2)
		n, _ := strconv.Atoi(arg(3))
		delay := time.Duration(0)
		if len(os.Args) > 4 {
			var err error
			delay, err = time.ParseDuration(os.Args[4])
			if err != nil {
				fatal(err)
			}
		}
		for i := 1; i <= n; i++ {
			fmt.Printf("%s%d\n", prefix, i)
			if delay > 0 {
				time.Sleep(delay)
			}
		}
	case "argv":
		// argv: echo the arguments this process ACTUALLY received, one per line. A
		// test asserting the argv gofer built reads it from the child's own view
		// rather than from what gofer intended to send.
		for _, a := range os.Args[2:] {
			fmt.Println(a)
		}
	case "printf":
		fmt.Print(arg(2))
	case "pty-echo":
		// pty-echo <banner> [tick]: print the banner, then echo every stdin line as
		// "ECHO:<line>" — the stand-in for an agent TUI in the pty tests. A tick
		// duration makes the child keep printing "TICK:<n>" forever, i.e. a terminal
		// that never goes quiet (the InitialInput timeout case).
		fmt.Println(arg(2))
		if len(os.Args) > 3 {
			d, err := time.ParseDuration(os.Args[3])
			must(err)
			if d > 0 {
				go func() {
					for i := 1; ; i++ {
						fmt.Printf("TICK:%d\n", i)
						time.Sleep(d)
					}
				}()
			}
		}
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			fmt.Println("ECHO:" + sc.Text())
		}
	case "pty-exit-banner":
		// pty-exit-banner <exit-line> <session-id>: stand in for a TUI which
		// only prints its resume banner after receiving the graceful exit command.
		fmt.Println("READY")
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) == arg(2) {
				fmt.Println("omp --resume " + arg(3))
				return
			}
		}
	case "pty-store-session":
		// pty-store-session <file> <id>: persist a CLI-style session metadata
		// header before waiting for terminal input.
		cwd, err := os.Getwd()
		must(err)
		body, err := json.Marshal(map[string]string{"type": "session", "cwd": cwd, "id": arg(3)})
		must(err)
		must(os.WriteFile(arg(2), append(body, '\n'), 0o600))
		fmt.Println("READY")
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) == "/exit" {
				return
			}
		}
	case "cat-file":
		// cat-file <path>: replay a fixture byte-for-byte on stdout (used by tests
		// that need a realistic multi-line agent stream without argv size limits).
		b, err := os.ReadFile(arg(2))
		must(err)
		_, err = os.Stdout.Write(b)
		must(err)
	case "cat-file-sleep":
		// cat-file-sleep <path> <duration>: replay a fixture on stdout, then stay alive —
		// the stand-in for an agent that keeps running after the budget is crossed, so a
		// test can prove the job was KILLED rather than allowed to finish.
		b, err := os.ReadFile(arg(2))
		must(err)
		_, err = os.Stdout.Write(b)
		must(err)
		d, err := time.ParseDuration(arg(3))
		if err != nil {
			fatal(err)
		}
		time.Sleep(d)
	case "stdout-sleep":
		fmt.Println(arg(2))
		d, err := time.ParseDuration(arg(3))
		if err != nil {
			fatal(err)
		}
		time.Sleep(d)
	case "write-result-file":
		name := arg(2)
		content := arg(3)
		must(os.WriteFile(filepath.Join(mustEnv("GOFER_RESULT_DIR"), name), []byte(content), 0o644))
	case "write-files":
		// write-files <path> <content> [<path> <content> ...]: create each file
		// (parents included) relative to the process cwd — the job-side fixture for
		// the XFER-01 X2 collect tests, where a job's output is what a glob matches.
		for i := 2; i+1 < len(os.Args); i += 2 {
			p := os.Args[i]
			if dir := filepath.Dir(p); dir != "." {
				must(os.MkdirAll(dir, 0o755))
			}
			must(os.WriteFile(p, []byte(os.Args[i+1]), 0o644))
		}
	case "copy-file":
		// copy-file <src> <dst>: copy a file (parents included) relative to the
		// process cwd. A collect test uses it to prove a --upload landed BEFORE the
		// agent ran: the bytes it reads are the bytes the collected file carries.
		src := arg(2)
		dst := arg(3)
		b, err := os.ReadFile(src)
		must(err)
		if dir := filepath.Dir(dst); dir != "." {
			must(os.MkdirAll(dir, 0o755))
		}
		must(os.WriteFile(dst, b, 0o644))
	case "append-file-sleep":
		mustAppend(arg(2), arg(3))
		d, err := time.ParseDuration(arg(4))
		if err != nil {
			fatal(err)
		}
		time.Sleep(d)
	case "cat-equals":
		b, err := os.ReadFile(arg(2))
		must(err)
		if string(b) != arg(3) {
			os.Exit(1)
		}
	case "excl-guard":
		// excl-guard <path> [hold]: create <path> EXCLUSIVELY (O_EXCL), hold it for the
		// duration, then remove it. It is the job-side witness of MUTUAL EXCLUSION: a
		// second process that finds the marker already there exits 3, so a test can prove
		// two jobs never overlapped the same working directory.
		path := arg(2)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			fmt.Fprintln(os.Stderr, "directory already held: "+path)
			os.Exit(3)
		}
		_, _ = f.WriteString("held\n")
		_ = f.Close()
		time.Sleep(durationArg(3))
		must(os.Remove(path))
	case "rendezvous":
		// rendezvous <dir> <id> [wait]: drop <dir>/<id>, then wait until a SECOND file
		// appears in <dir> (or the window elapses). It is the complementary witness — that
		// two jobs DID overlap: run the same dir with different ids from two jobs and each
		// exits 0 only if both were alive at once, while a serialized pair times out (4).
		dir := arg(2)
		id := arg(3)
		must(os.MkdirAll(dir, 0o755))
		must(os.WriteFile(filepath.Join(dir, id), []byte(id), 0o644))
		deadline := time.Now().Add(durationArg(4))
		for time.Now().Before(deadline) {
			ents, err := os.ReadDir(dir)
			must(err)
			if len(ents) >= 2 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		fmt.Fprintf(os.Stderr, "rendezvous timed out: no peer job arrived in %s\n", dir)
		os.Exit(4)
	case "spawn-child":
		// spawn-child <pidfile> [hold]: start a CHILD of this process (the same testcmd
		// binary, `sleep <hold>`) that INHERITS this process's stdout and stderr, publish
		// the child's pid to <pidfile>, then sleep <hold> here too (default 1m). It is the
		// descendant a process-tree kill test needs: it holds the parent's stdio pipes, so
		// a direct-child-only kill leaves cmd.Wait blocked and the grandchild running —
		// exactly the ACP-02 shape (npx → claude-code-acp). The parent never reaps the
		// child on purpose: both must be killed by whoever owns the tree. A <pidfile> of
		// "-" publishes nothing (the fake ACP agent publishes THIS process's pid itself
		// and must stay the file's only writer); otherwise the pid is renamed into place
		// whole, so a reader never sees an empty or partial file.
		pidFile := arg(2)
		hold := durationArg(3)
		if hold <= 0 {
			hold = time.Minute
		}
		self, err := os.Executable()
		must(err)
		child := exec.Command(self, "sleep", hold.String())
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		must(child.Start())
		if pidFile != "-" {
			must(tracker.AtomicWriteFile(pidFile, []byte(strconv.Itoa(child.Process.Pid))))
		}
		time.Sleep(hold)
	case "spawn-detached":
		// spawn-detached <pidfile> <hold> [stay]: start a CHILD (`tick <pidfile>.tick <hold>`)
		// with NO inherited stdio, publish its pid to <pidfile> (renamed into place whole), then
		// exit 0 at once — or, with the third argument "stay", sleep <hold> here too. It is
		// the descendant an allow_detach test needs: a background service that outlived
		// its command and holds none of the job's output pipes, so the job returns
		// promptly and the child's survival is the only thing left to observe.
		pidFile := arg(2)
		hold := durationArg(3)
		if hold <= 0 {
			hold = time.Minute
		}
		self, err := os.Executable()
		must(err)
		child := exec.Command(self, "tick", pidFile+".tick", hold.String())
		must(child.Start())
		must(tracker.AtomicWriteFile(pidFile, []byte(strconv.Itoa(child.Process.Pid))))
		if len(os.Args) > 4 && os.Args[4] == "stay" {
			time.Sleep(hold)
		}
	case "tick":
		// tick <file> <hold>: for <hold>, rewrite <file> with an ever-growing counter
		// every 20ms. A test that must prove a process is STILL RUNNING (not merely a
		// not-yet-reaped zombie, which a pid probe also reports as alive) waits for the
		// counter to move.
		file := arg(2)
		deadline := time.Now().Add(durationArg(3))
		for n := 1; time.Now().Before(deadline); n++ {
			_ = tracker.AtomicWriteFile(file, []byte(strconv.Itoa(n)))
			time.Sleep(20 * time.Millisecond)
		}
	case "exit-leave-holder":
		// exit-leave-holder <hold>: print, start a child that keeps this process's
		// stdout/stderr open for <hold>, and exit 0 at once — an agent whose descendant
		// outlives it while still holding the job's output pipe (gofer-uyou).
		self, err := os.Executable()
		must(err)
		child := exec.Command(self, "sleep", durationArg(2).String())
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		must(child.Start())
		fmt.Println("answer complete")
	case "interaction-wrapper":
		interactionWrapper(arg(2))
	case "mcp-server":
		// mcp-server: a minimal MCP stdio server with one tool, named by
		// $MCPTEST_TOOL (default "ping") — the MCP probe tests read the name back to
		// prove the declared environment reached the server process.
		name := os.Getenv("MCPTEST_TOOL")
		if name == "" {
			name = "ping"
		}
		srv := mcp.NewServer(&mcp.Implementation{Name: "mcptest", Version: "0.1"}, nil)
		mcp.AddTool(srv, &mcp.Tool{Name: name, Description: "test tool"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
		})
		must(srv.Run(context.Background(), &mcp.StdioTransport{}))
	case "acp-fake":
		// acp-fake [--stop-reason X] [--slow] [--refuse-load] [--delay D]: the
		// in-repo fake ACP agent (internal/acp/acptest) used as a test double by
		// the acp client and acp-agent end-to-end tests.
		os.Exit(acptest.Main(os.Args[2:]))
	case "merge-driver":
		// merge-driver <base> <ours> <theirs> [<path>]: the tracker git merge
		// driver (`gofer repo merge-driver`) for the end-to-end git merge test.
		name := ""
		if len(os.Args) > 5 {
			name = os.Args[5]
		}
		os.Exit(tracker.RunMergeDriver(arg(2), arg(3), arg(4), name, os.Stderr))
	case "changelog-merge":
		// changelog-merge <base> <ours> <theirs> [<path>]: the CHANGELOG git merge
		// driver (`gofer repo changelog-merge`) for the end-to-end git merge test.
		name := ""
		if len(os.Args) > 5 {
			name = os.Args[5]
		}
		os.Exit(changelog.RunDriver(arg(2), arg(3), arg(4), name, changelog.Options{}, os.Stderr))
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

func arg(i int) string {
	if len(os.Args) <= i {
		fmt.Fprintf(os.Stderr, "missing arg %d\n", i)
		os.Exit(2)
	}
	return os.Args[i]
}

// emitSendTurn prints one turn the way Claude Code 2.1.318 / 2.1.292 reports a
// SendMessage call (the frames T0 froze): the assistant tool_use, the user
// tool_result carrying the tool's JSON result (and the same object as
// tool_use_result), then the result frame whose text is retell. The default is a
// successful send; GOFER_TEST_STREAM_JSON_FAIL makes the tool report a failure and
// uses its value as the tool's message, so a resident path can be judged on a real
// failure shape.
func emitSendTurn(to, retell, toolUseID string) {
	success, message := true, "“"+retell+"” → "+to+"; in that session's inbox, not yet read by its Claude"
	if fail := os.Getenv("GOFER_TEST_STREAM_JSON_FAIL"); fail != "" {
		success, message = false, fail
	}
	assistant, _ := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{
		"role":    "assistant",
		"content": []any{map[string]any{"type": "tool_use", "id": toolUseID, "name": "SendMessage", "input": map[string]any{"to": to, "message": retell}}},
	}})
	toolResult, _ := json.Marshal(map[string]any{"success": success, "message": message})
	user, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{
		"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": toolUseID,
			"content": []any{map[string]any{"type": "text", "text": string(toolResult)}}}},
	}, "tool_use_result": map[string]any{"success": success, "message": message}})
	fmt.Println(string(assistant))
	fmt.Println(string(user))
	fmt.Printf(`{"type":"result","result":%q,"is_error":false,"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":20,"cache_creation_input_tokens":1},"total_cost_usd":0.25}`+"\n", retell)
}

// durationArg parses os.Args[i] as a Go duration, or 0 when the argument is absent
// (an optional trailing "how long" for the witness modes).
func durationArg(i int) time.Duration {
	if len(os.Args) <= i {
		return 0
	}
	d, err := time.ParseDuration(os.Args[i])
	if err != nil {
		fatal(err)
	}
	return d
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		fmt.Fprintf(os.Stderr, "missing env %s\n", key)
		os.Exit(2)
	}
	return v
}

func must(err error) {
	if err != nil {
		fatal(err)
	}
}

func mustAppend(path, text string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	must(err)
	defer f.Close()
	_, err = f.WriteString(text)
	must(err)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(2)
}

func interactionWrapper(jobID string) {
	base := mustEnv("BRIDGE_BASE")
	token := mustEnv("BRIDGE_TOKEN")
	body := []byte(`{"type":"question","prompt":"need input"}`)
	req, err := http.NewRequest(http.MethodPost, base+"/v1/jobs/"+jobID+"/interactions", bytes.NewReader(body))
	must(err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	must(err)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "interaction create status=%d\n", resp.StatusCode)
		os.Exit(1)
	}
	for i := 0; i < 200; i++ {
		req, err := http.NewRequest(http.MethodGet, base+"/v1/jobs/"+jobID+"/interactions", nil)
		must(err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		must(err)
		var obj struct {
			Interactions []struct {
				Answer string `json:"answer"`
			} `json:"interactions"`
		}
		err = json.NewDecoder(resp.Body).Decode(&obj)
		_ = resp.Body.Close()
		must(err)
		for _, it := range obj.Interactions {
			if it.Answer != "" {
				fmt.Println("ANSWER=" + it.Answer)
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Fprintln(os.Stderr, "no-answer")
	os.Exit(1)
}
