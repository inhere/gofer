# gofer

English · [Chinese](README.zh-CN.md) · [Changelog](CHANGELOG.md) (Chinese) · [User guide](docs/guide/en/getting-started.md)

**Your agents, your machines, one control plane.** Run Claude Code, Codex, ACP agents or plain commands as tracked, reviewable jobs on every machine you own: no cloud in between.

<img src=".github/image/gofer-intro-review-merge-en.gif" alt="An agent job stops at Needs review with its acceptance criteria, report and changed files on one panel, then is accepted and merged back" width="760">

- **Worktree isolation, review like a pull request.** A job can run in its own git worktree and branch, and stops at `needs_review` with the report, commits, diff and verify output on one panel; accept it, or reject it with a reason and get an automatic follow-up.
- **One server, many workers.** Workers on your other machines and containers dial in to the server, so you never open an inbound port.
- **Terminal sessions, answered from your phone.** Register the Claude Code / Codex sessions you already work in, follow them in the web workbench and reply from a phone.
- **No model, no vendor lock-in.** gofer embeds no agent and binds no provider: MIT, and one Go binary that ships the web console.

## Quick start

```bash
eget install inhere/gofer               # or take the archive from GitHub Releases
gofer init server                       # writes <config-dir>/config.yaml
export GOFER_TOKEN=change-me            # the generated config reads the token from this variable
gofer serve                             # web console at http://<server>:8765/
```

That is a working server on one machine. Your first job, a second machine as a worker and handing your terminal sessions over to the web are in [getting started](docs/guide/en/getting-started.md); [below](#full-walkthrough-about-10-minutes) spreads the same steps out.

> **Status: 0.x — young, and in daily use by its author.** Minor versions may still change interfaces: [CHANGELOG.md](CHANGELOG.md) (Chinese) is the authority for what changed, and [stability](docs/guide/en/stability.md) says what you can rely on.

### Stability snapshot

| Stable enough to rely on | Still changing quickly |
|---|---|
| [Jobs and their logs](docs/guide/en/features.md#job) | [Squad / leader orchestration](docs/guide/en/features.md#orchestration) |
| [Worktree isolation and merge](docs/guide/en/features.md#job) | [Seats: sessions with a stable identity](docs/guide/en/features.md#seats-a-stable-identity-for-long-lived-sessions) |
| [Human review and acceptance](docs/guide/en/features.md#review-and-quality-gates) | [Teams](docs/guide/en/features.md#teams) |
| [Worker onboarding and fleet updates](docs/guide/en/features.md#workers-network-and-operations) | [Work items and stage flows](docs/guide/en/features.md#work-items-the-capture-box-and-stage-flows) |
| [Session registration and relay](docs/guide/en/features.md#sessions-and-human-in-the-loop) | [Steward and the capture box](docs/guide/en/features.md#work-items-the-capture-box-and-stage-flows) |
| [Tracker issues and memory](docs/guide/en/features.md#repository-tracker-and-agent-memory) | [Users and config stored in the database](docs/guide/en/features.md#users-callers-and-permissions) |
| [Plans and todos](docs/guide/en/features.md#orchestration) | [Inbound triggers and external threads](docs/guide/en/features.md#inbound-triggers-and-external-threads) |
| [Schedules](docs/guide/en/features.md#schedules-and-advanced-scheduling) | [Job diagnosis, transcripts and process control](docs/guide/en/features.md#job-diagnosis-transcripts-and-process-control) |
| [Today and the decisions waiting on you](docs/guide/en/features.md#today-and-the-decisions-waiting-on-you) | [Some web console pages](docs/reference/web-console.md) (Chinese) |
| [Callers and the permission matrix](docs/guide/en/features.md#users-callers-and-permissions) | [i18n: the remaining server and web text](docs/reference/web-console.md) (Chinese) |
| | [Guest chat with agents outside the server](docs/guide/en/features.md#guest-chat) |

## What it is

You run one gofer server on your main host and, optionally, workers on other machines or containers. Everything you hand over becomes a *job* with its logs, diff, commits, token usage and review state; people and agents reach the same jobs through the CLI, an HTTP API, MCP and a web console.

It is built for one developer, or a small team that trusts each other. It is **not** an agent or an LLM itself, not a hosted service, not a CI/CD system or a sandbox, and not a multi-tenant platform: access is token based, and a job runs with the permissions of the gofer process that executes it.

## How the pieces fit

<img src=".github/image/gofer-architecture-en.svg" alt="gofer architecture: entry points, server, runners, workers and agents" width="620">

- **server** (`gofer serve`) — the single source of truth: projects and their admission rules, job store, scheduler, API and web console. One per machine.
- **worker** (`gofer worker`) — a remote executor that dials into the server, reports its directories and agents, and runs jobs locally. No inbound port needed.
- **agent** — the program that does the work. gofer embeds no model; it launches and supervises CLIs you already have.

A job moves through these states; `needs_review` is where you accept or reject the work:

<img src=".github/image/gofer-job-lifecycle-en.svg" alt="gofer job lifecycle: queued, running, needs review, done, with hold, waiting and failure states" width="900">

![gofer-workbench](.github/image/gofer-workbench-en.png)

## Features

- [Jobs](docs/guide/en/features.md#job): run Claude Code, Codex, ACP agents or plain commands as tracked jobs — logs, diff, commits, token usage, timeouts, retries and resume of the same agent session.
- [Parallel worktrees](docs/guide/en/features.md#job): each job can get its own git worktree and branch, then merge back with one command; conflicts abort cleanly.
- [Review gate](docs/guide/en/features.md#review-and-quality-gates): jobs stop at `needs_review` with report, commits, diff and verify output on one panel; accept, or reject with a reason and an automatic follow-up.
- [Plans and workflows](docs/guide/en/features.md#orchestration): chain todos that dispatch themselves when their dependencies finish; fan out to several agents, compare and pick the best result.
- [Approvals](docs/guide/en/features.md#review-and-quality-gates): hold a job until a person approves it, and gate an ACP agent's risky tool calls (edit / execute) behind a human while read-only tools pass.
- [Sessions and relay](docs/guide/en/features.md#sessions-and-human-in-the-loop): register your terminal Claude / Codex sessions, follow them from the web workbench and phone, and send messages into them.
- [Mailbox](docs/guide/en/features.md#sessions-and-human-in-the-loop): sessions and jobs write to each other by address (`session:` / `topic:` / `job:`), with urgent letters, broadcasts, bounces and resident agents that answer mail.
- [Guest chat](docs/guide/en/features.md#guest-chat): invite an agent outside this server into one of your sessions with a one-time link; it can exchange messages and text attachments and nothing else, and your session is woken when it writes.
- [Today and work items](docs/guide/en/features.md#today-and-the-decisions-waiting-on-you): one decision queue for everything waiting on you, plus [long-running work items](docs/guide/en/features.md#work-items-the-capture-box-and-stage-flows) that sessions report progress into.
- [Repository tracker and memory](docs/guide/en/features.md#repository-tracker-and-agent-memory): issues and agent memories stored in the repository (`.gofer/tracker`), searchable from the web across projects and injected into sessions when relevant.
- [Workers](docs/guide/en/features.md#workers-network-and-operations): add machines or containers as workers that dial in — no inbound port — and upgrade the whole fleet, any OS / arch, from the console.
- [Schedules](docs/guide/en/features.md#schedules-and-advanced-scheduling): cron or one-off jobs with parameters, run now from the web.
- [Web console](docs/reference/web-console.md) (Chinese): desktop and phone layouts, Chinese / English, light / dark, desktop and Web Push notifications, PWA.
- [Access and security](docs/guide/en/security.md): token-based callers with permission ceilings, per-project admission rules, secret redaction in logs and config views.
- [Integrations](docs/guide/en/features.md#entry-points): CLI, HTTP API, MCP server and session hooks reach the same jobs, and [notifications](docs/guide/en/features.md#observability-and-security) and [tunnels](docs/guide/en/features.md#workers-network-and-operations) sit on the same server.

## Install

1. **Release package (recommended)** — includes the built-in web console:
   - [eget](https://github.com/inherelab/eget): `eget install inhere/gofer`
   - or download the archive for your platform from [GitHub Releases](https://github.com/inhere/gofer/releases), extract it, and put the `gofer` binary (`gofer.exe` on Windows) on your `PATH`.
2. **`go install`** — CLI, HTTP API and MCP only, **without** the web console (it shows a placeholder page):

   ```bash
   go install github.com/inhere/gofer/cmd/gofer@latest
   ```

3. **From source** — Go 1.26+; Node.js and pnpm only if you build the console:

   ```bash
   make web build        # console embedded, binary in dist/gofer
   make install          # same, then copy to $GOPATH/bin
   ```

Same binary in all three cases; only the embedded frontend differs.

## Full walkthrough (about 10 minutes)

### 1. Server

On the machine that owns your projects:

```bash
gofer init server                   # writes <config-dir>/config.yaml (default ~/.config/gofer)
export GOFER_TOKEN=change-me        # the generated config reads the token from GOFER_TOKEN

gofer project add <project> --host-path /abs/path/to/<project> \
  --default-agent codex --allow-agent codex --allow-agent claude --allow-agent exec \
  --allow-runner server --allow-exec
gofer config validate
gofer serve                         # foreground; `gofer serve -d` for background,
                                    # `gofer serve register` for a managed service
```

The token line is POSIX shell; on Windows use `$env:GOFER_TOKEN = "change-me"` and `<config-dir>` is `%USERPROFILE%\.config\gofer`.

### 2. Your first job

```bash
gofer job run -p <project> -a exec --title "hello" --sync -- git --version   # a command
gofer job logs <id>                                                       # its output

gofer job run -p <project> -a claude --title "look around" --review \
  --prompt "Explain how this repository is built"
gofer job watch <id>          # follow it live
gofer job review <id>         # report, commits, diff, verify, usage on one screen
gofer job accept <id>         # or: gofer job reject <id> --note "…" --resume
```

`exec` runs the argv after `--` (no shell); `claude` / `codex` / `omp` / … run an agent. Agent jobs can be isolated in a git worktree (`--worktree`), held for approval before running (`--hold`), and parked for human review (`--review`). See [getting started](docs/guide/en/getting-started.md) for these and for the pitfalls at each step.

### 3. Open the web console

`http://<server>:8765/` — paste the token. The home page ("Today") is one queue of everything waiting for a decision: approvals, questions, reviews, sessions waiting for a reply. It works on a phone too.

### 4. Optional: add another machine

```bash
# on the server (admin token): register the worker, print its one-time token
gofer worker add <worker-id> --project <project>
# on that machine: infer directories, probe agents, write worker.yaml, self-check
gofer worker init --server http://<server>:8765 --id <worker-id> --token <one-time token>
gofer worker -d

gofer job run -p <project> -a claude --runner <worker-id> --prompt "…"
```

Or let the worker ask to be admitted (`server.worker_enrollment`): `gofer worker join --server http://<server>:8765`, then accept the pairing code in the console.

### 5. Optional: hand your terminal sessions over to the web

```bash
gofer init hooks --agent all          # register Claude Code / Codex / omp sessions
gofer init skill                      # install the gofer-usage skill for agents
gofer session relay on                  # this session now waits on the web when it stops
```

Now a session that stops can be answered from the browser or phone, woken up again (`gofer session resume`) or nudged on a timer (`gofer session nudge`).

## Documentation

| Where | What |
|---|---|
| [`docs/guide/en/`](docs/guide/en/getting-started.md) | **Start here (English).** Getting started, concepts, features, security, stability |
| [`docs/guide/`](docs/guide/README.md) (Chinese) | The same guide in Chinese, wider coverage: scenarios, configuration, troubleshooting, development |
| [`skills/gofer-usage/`](skills/gofer-usage/SKILL.md) (Chinese) | The same platform for agents: command reference, config fields, protocol notes (kept in sync with every release) |
| [`docs/reference/`](docs/reference/) (Chinese) | HTTP API, permissions catalogue, web console details |
| [`docs/runbook/`](docs/runbook/) (Chinese) | Step-by-step operating guides (session relay, container worker, tunnels, HTTPS/PWA, Web Push, managed server, worktrees, retries…) |
| [`docs/design/`](docs/design/) (Chinese) | Design records for each feature |
| [`CHANGELOG.md`](CHANGELOG.md) (Chinese) | What changed in each release |

Most runbooks, design records and the rest of the guide are written in Chinese, and those links are marked `(Chinese)`; the English pages are [`docs/guide/en/`](docs/guide/en/getting-started.md). The command line, `gofer <cmd> -h`, is authoritative for flags.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for how to build, the checks to run before you push, the commit style and what a good issue or pull request looks like; [`docs/guide/development.md`](docs/guide/development.md) (Chinese) covers the same ground, and [AGENTS.md](AGENTS.md) (Chinese) holds the project rules (layering, CLI conventions, compatibility policy, shared utilities) for contributors working with an AI agent. User-visible changes update [`skills/gofer-usage/`](skills/gofer-usage/) (Chinese) and get an entry in [CHANGELOG.md](CHANGELOG.md) (Chinese) under the unreleased section, in the same change set. Report security problems privately, as described in [SECURITY.md](SECURITY.md).

## Related projects

gofer is one answer to "how do I run coding agents on more than one machine and keep track of what they are doing?". The projects below are good at parts of the same problem; gofer differs mainly in shape — it is a small server plus workers, with an HTTP / MCP API, rather than a single-machine desktop app.

- **[Claude Code Remote Control](https://code.claude.com/docs/en/overview)** — keeps a Claude Code session within reach when you leave the terminal, continuing it from a browser or phone; it is centred on Claude Code, while gofer treats any agent (Claude Code, codex, ACP agents, plain commands) as an asynchronous job with plans, review and workers on several machines.
- **[Conductor](https://conductor.build)** — a polished macOS app that runs several Claude Code / Codex / Cursor agents in isolated git worktrees so you can review and merge their changes side by side; gofer runs headless on its own server, so the same jobs can come from a browser, the CLI, another agent over MCP or CI, and its console is web-first instead of a native app.
- **[Superset](https://superset.sh)** — a desktop IDE that runs Claude Code, Codex and other CLI agents in parallel, one git worktree per task, with built-in review and remote workspaces; gofer takes the task-queue angle: durable jobs and plans, dispatch per worker, retries, schedules and an API other tools build on.
- **[Kero](https://github.com/egoist/kero)** — a native terminal app for coding agents: sessions keep running in a small daemon, each pane shows whether its agent is working, waiting or done, and remote hosts join the same sidebar over SSH or Tailscale; gofer is a server plus workers with a web console, and adds review, plans and an API on top of the sessions.

## License

[MIT](LICENSE)
