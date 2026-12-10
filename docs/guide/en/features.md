# Features

What gofer offers, by area, one line per capability. The full usage reference is the [gofer-usage skill](../../../skills/gofer-usage/SKILL.md) (Chinese, written for agents and kept in sync with every release) and its [command reference](../../../skills/gofer-usage/references/commands.md) (Chinese); flags are always whatever `gofer <command> -h` says, and HTTP endpoints are in [`docs/reference/http-api.md`](../../reference/http-api.md) (Chinese).

Most of the pages linked from here are Chinese: a link is marked `(Chinese)`, and a line that opens with `Reference (Chinese):` means every link on it is Chinese. Commands, flags and field names in them are the same ones you type. How much of this you can rely on is in [stability.md](stability.md).

## Job

- Submit from CLI flags, from a markdown task file with YAML frontmatter (`-f task.md`), or from a task-book template rendered by the server (`-t <name> --var k=v`, `gofer template ls|show`).
- Sync or async (`--sync`, `--wait`), plus `--read-only`, `--model`, `--max-tokens / --max-cost / --max-turns`, `--timeout`, `--retry`, `--fallback`, `--env`, `--upload` / `--collect`.
- Isolation: a directory lock per working directory (`--lock`, `--shared-dir`, `--exclusive-dir`, `--lock-wait`) and managed worktrees (`--worktree`, `gofer job worktree ls|merge|rm`).
- Continue work: `job resume` (same agent session, `--mode`, `--agent` to switch within the family), `job rerun`, `--from-session`, automatic resume on provider-side errors, failover to a backup agent.
- Interaction: `--interactive` pty jobs can be attached in the browser; `--session` opens a persistent ACP session.
- Wake-ups: `gofer job wakeup create` resubmits a finished job on a timer or on an event.

Reference (Chinese): [jobs in depth](../../../skills/gofer-usage/references/job-advanced.md) · [worktrees](../../runbook/parallel-jobs-with-worktree.md) · [retry](../../runbook/2026-09-22-job-retry-runbook.md).

## Job diagnosis, transcripts and process control

- `gofer job diagnose <id>` answers in one line why a job ended: the termination reason (`ok`, `agent_error`, `transient`, `stalled`, `interrupted` when a gofer restart killed it, `timeout`, `budget`, `cancelled`, `worktree_gone`, `caller_disabled`, `session_ended`, `unknown`), the resume chain and the earliest failing job in it, a five-point timeline (queued / started / first output / last output / end — a missing point says "unknown"), then evidence, what is unknown and suggested next steps. `--json` for scripts; the job page has the same as a "Diagnosis" drawer.
- `gofer job transcript <id>` reads a long record turn by turn instead of one huge log: an outline by default, then `--turns A-B`, `--head N`, `--tail N`, `--search "literal"` or `--out <file>` to export it. It is built from the per-turn records written during the run and, for ACP jobs, from the structured transcript (including jobs on a worker); other agents fall back to the whole stdout. `job show` and `job logs` end with the turn count for a multi-turn job.
- Processes a job starts end with it however it ends: timeout and cancel kill the whole tree, and on Windows a normal exit does too, including anything started through Git Bash. `--allow-detach` lets a background service outlive the job, for non-interactive jobs only: it has to redirect its own input and output, gofer does not track it (no lease, no expiry, no one-click stop — use a pid file or a service manager, and never kill by process name), it cannot be combined with `--worktree`, and a worker must speak protocol v34 or newer.

Still changing: the list of termination reasons and the evidence behind them are still filling out.

Reference (Chinese): [job diagnosis, transcripts and detached processes](../../../skills/gofer-usage/references/job-advanced.md) · [troubleshooting](../../../skills/gofer-usage/references/troubleshooting.md).

## Review and quality gates

- `--verify '<cmd>'`: after the agent stops, run a check on the executing machine; non-zero exit fails the job.
- `--review`: the job stops at `needs_review`; only a person can accept it (`gofer job accept`) or reject it (`gofer job reject --note … --resume`).
- `--hold [--hold-reason "…"]`: the job stops at `awaiting_approval` **before** it runs, for outward or irreversible operations the agent's own permissions block (a `git push`, a release, an outgoing message). A person approves it in the job page (works on a phone) or with `gofer job approve <id>`; a rejection or a timeout cancels it and nothing runs. An agent cannot approve its own held job.
- `--acceptance` and `--scope` go into the prompt and into the review panel; changes outside the scope are flagged, and out-of-scope findings can be filed as issues with `gofer job findings <id> --create-issues`.
- Uncommitted-changes guard (`on_uncommitted`), a tool-call approval gate for ACP agents (project `approval`), enforced rules (`gofer agent rule`) and skill binding (`gofer agent skill`).

Reference (Chinese): [hold and approval](../../../skills/gofer-usage/references/hold-approval.md) · [ACP agent auth and approvals](../../runbook/2026-09-25-acp-agent-auth-runbook.md).

## Orchestration

- Plans and todos: `gofer plan create|add-todo|set-todo|run|pause|resume|dispatch|import`, plan handoff notes, decisions (`gofer plan ask`, MCP `gofer_ask_human`), kanban view in the console.
- Workflows: `gofer workflow run|show|pick|template`, several agents on the same step with a comparison and a pick.
- A `@agent` mention in a comment dispatches a job for it (only mentions in a *person's* comment dispatch); leader rounds can be turned on per plan.

Reference (Chinese): [plans and workflows](../../../skills/gofer-usage/references/plans-workflows.md) · [comments](../../runbook/2026-09-23-comments-runbook.md).

## Schedules and advanced scheduling

- `gofer schedule add|list|show|edit|enable|disable|run|rm|rotate-token`: a job on a cron expression, after a delay (`--delay`) or at a time (`--at`), with an optional webhook trigger and its own token, declared parameters (`--param-def NAME:type=default#desc`) and `--param K=V` at run time.
- Overlap policy: `--overlap skip` (the default for a new schedule) drops a run while a job of that schedule is still unfinished, `allow` submits anyway. `--max-runs N` disables the schedule after N scheduled runs, and `--max-failures N` (3 by default) pauses it after that many consecutive failures and raises a card in Today. The counters only count scheduled runs — a manual run or a webhook neither adds to them nor resets them, and enabling the schedule by hand clears the failure count.
- Precheck: `--precheck '<argv>'` runs on the server before dispatch, without a shell. Exit code 0 submits, 2 skips this round (not a failure), anything else or a timeout counts as a failed round; the tail of its output reaches the job as `GOFER_PRECHECK_OUTPUT` and `{{precheck_output}}`, and `--precheck-skip-unchanged` skips the round when that output equals the previous dispatched one. Setting a precheck needs the `schedule.precheck` permission (root admin only by default) and cannot be used on a schedule that targets a remote runner.
- Cross-run context (`--context on`): each run gets `GOFER_SCHEDULE_ID`, `GOFER_SCHEDULE_RUN`, `GOFER_PREV_JOB_ID`, `GOFER_PREV_STATUS` and `GOFER_PREV_RECEIPT`, and an agent job's prompt gains a short preamble saying which run this is and how the previous one ended.
- Patrol receipts: an agent job reports `skip` through `gofer_submit_result` (or `gofer job result`) when a round found nothing new; that round sends no completion notification and raises no card. `--missing-receipt-alert N` (3 by default) raises a card when that many consecutive rounds end without any receipt.
- A schedule can deliver text to a seat instead of submitting a job: `gofer seat schedule <name> --cron '…' --text "…"` — see [seats](#seats-a-stable-identity-for-long-lived-sessions).

Cron, one-off and webhook schedules are stable; the advanced half above is still changing — fields may be added or changed, and a receipt is only recognised from `gofer_submit_result`, never inferred from the reply text.

Reference (Chinese): [schedules](../../runbook/2026-06-30-cron-schedule-runbook.md) · [command reference, schedule section](../../../skills/gofer-usage/references/commands.md).

## Sessions and human in the loop

- Terminal session relay: after `gofer init hooks`, a stopped Claude Code / Codex / omp session can wait for a reply in the browser (`gofer session relay auto|on|off`, `session say`), be woken up (`session resume`) or nudged on a timer (`session nudge`).
- Claude Code permission prompts and multiple-choice questions are mirrored into the web console; ACP and pty sessions are visible in the workbench; with the optional HTTPS listener (`server.tls`, `gofer tool cert`) you can install the console as a PWA and receive web push.
- Mailbox: `gofer session mail send|ls|read|reply|cancel` between people, sessions and jobs, addressed to `session:` / `topic:` / `job:` / `path:` / `agent:` / `seat:` / `team:`; urgent letters jump ahead, letters can be broadcast, a letter that matches no single address bounces to "needs assignment", and resident agents configured in `mail.agents` answer mail in `agent:<name>` addresses. `/mail` in the console.
- Things that wait for a person — an approval, a question, a review, a session reply — all land in [Today](#today-and-the-decisions-waiting-on-you). A session whose last line is the `[needs-reply]` marker counts as waiting once a grace period has passed, unless it is supervising a job.

Reference (Chinese): [sessions and relay](../../../skills/gofer-usage/references/sessions-relay.md) · [session relay runbook](../../runbook/session-relay.md) · [mailbox](../../runbook/2026-10-18-mailbox-runbook.md) · [web push](../../runbook/web-push.md).

## Seats: a stable identity for long-lived sessions

- A seat is a named position in a project — purpose, charter, the session sitting in it and its history — for work that goes on for weeks while the underlying session keeps being replaced (a terminal restart, another machine, a new session id).
- `gofer seat add <name> --purpose "…" --charter "…"` (the charter can come from `@file`, re-read at every start; `--charter-template flow` gives the built-in design → review → plan → implement → verify convention). `seat ls|show|set|rm`, and `seat rm` archives a seat and frees the name.
- `gofer seat bind <name> [--ref <session-or-job>] [--replace]` binds the session you are in, or a given one; `seat unbind` empties it. The charter is injected at every SessionStart by the relay hook, with a one-time continuation note for a new session, so a fresh session knows where it sits without you explaining again.
- `gofer seat open <name>` prints the command that returns to that seat on the right machine and directory (for a hosted ACP seat that has ended, add `--restart`). `--kind acp` makes the seat a gofer-hosted session job, which needs a worker at protocol v32 or newer.
- The workbench roster lists seats by project with a live status dot and the flow step each seat is on, and offers "continue in terminal", "open thread", "edit" and "archive"; `?seat=<id>` focuses one row, and any session row can be turned into a seat.
- A seat can be the target of a message instead of a job: `gofer seat schedule <name> --cron '…' --text "…"`. If the session is offline the text is queued (one entry per seat and schedule, dropped after 24 hours) and delivered when it comes back.

Experimental: the roster, scheduled text and the flow step shown in it are new. A hosted session also keeps holding its working directory until you `job end` it.

Reference (Chinese): [seats](../../../skills/gofer-usage/references/sessions-relay.md).

## Teams

- A team is one leader seat plus member seats inside one project: the conversations rotate, the relationships do not. `gofer team add <name> --leader <seat> [--brief "…"]`, `team member add|rm`, `team set`, `team ls|show`, `team rm`.
- Mail to `team:<name>[@<project>]` is routed by deterministic rules and every decision is written to a ledger: `gofer team say <name> "…"` with `@member` reaches only those members and otherwise the leader, a member's result goes to the leader, member-to-member relays are loop-protected (a pair over a limit in a row or in a day is re-sent to the leader), idempotency keys dedupe, and an ACP leader collects its letters merged. `gofer team routes` reads the rules and their outcome, `team show` the roster and the last decisions.
- A leader's turn gains a `[gofer · team]` block (protocol, roster, team brief) and must record an evaluation: `gofer team eval --outcome dispatched|idle|failed --reason "…"`. Three rounds in a row without one, every member offline, or a letter that needs forwarding raise a card in Today.
- Only a person can operate a team; `gofer_team_send` and `team eval` from a seated session are the two scoped exceptions, and a server-side seat table keeps them inside that team.
- Web: `/team` lists teams, `/team?id=<id>` shows members and the team timeline and lets you talk to the team.

Experimental: teams are a collaboration layer on top of plans and review, not a replacement for them.

Reference (Chinese): [teams](../../../skills/gofer-usage/references/teams.md).

## Today and the decisions waiting on you

- The home page (`/today`) is one queue of everything waiting for a decision, built only from structured facts and never from a model summary: to approve (an ACP tool call, a `--hold` job), to answer (`gofer_ask`, a session waiting for a reply, a terminal authorisation), to review, to finish (a plan whose delivery has not landed yet), plan stuck, your own jobs that failed, "needs you" (a schedule that paused itself, a token expiring or expired, a failing self-check) and letters waiting for an address.
- The same list drives the top-bar badge and the "needs action" column of `/inbox`; the other column, "just so you know", only carries completions of jobs *you* submitted. Read, clear and restore are per caller.
- Bare keys act on a card (`a` approve, `d` reject, `s` later, `r` reply, `i` open), `Ctrl/⌘+J` jumps to the next one, an action can be undone for a few seconds, "later" postpones for an hour, until 09:00 or until the related job ends, and focus mode shows one card at a time. Every write action carries a state fingerprint: if the state moved on, the action is refused and the card refreshes.
- `/approvals` lists the human approvals of `--hold` jobs, pending and decided; MCP `gofer_today_list` / `gofer_today_card` and `GET /v1/today` read the same queue.

The Today queue is a stable surface; the inbox lanes and card kinds behind it are still being added to.

Reference (Chinese): [web console, Today and waiting on you](../../../skills/gofer-usage/references/web-console.md) · [inbox rules](../../../skills/gofer-usage/references/server-config.md).

## Work items, the capture box and stage flows

- A work item is the card for "what I am doing": goal, status, blockers, next step, linked issues / plans / jobs / sessions and a timeline. `gofer work capture "…"` drops an idea into the capture box to sort out later, `gofer work dispatch <id> --to todo --plan <plan>` turns it into a plan todo, and `gofer work new|set|note|report` maintain it; the console's Works page shows both.
- An implementation work item can carry a stage flow, a visible checklist of the steps and what the current one is missing: `feature` = design → review → plan → doing → verify → done, `small` = doing → verify → done. `gofer stage start <issue> [--size small] [--repo sub/dir]`, then `stage status`, `stage brief` (the task book for the current step), `stage done`, `stage back --reason`, `stage blocked --reason`, `stage approve`, `stage finish`, `stage drop`, `stage ls`, `stage level record|remind`, `stage report`.
- Gates judge stored facts and git only, never prose: the design or plan document is linked and committed (`gofer work link --doc … --role …`), the review is a linked review job that passed or a person's approval, every todo is done, and verify is a workflow run on a commit at or after the doing step, using the project's check command. That command comes from the server's `stage.verify_cmd` or else from `.gofer/stage.yaml` as committed when the flow opened, so editing it on the branch does not open the gate; with no check command the step waits for a person.
- Delegation levels: `record` logs the action the flow would have taken, `remind` also mails the session "continue with <step>" for agent steps; `stage report` compares the two with what actually happened. Approving, finishing, dropping and changing the level are for a person only.
- Web: `/flows` lists flows (in progress / waiting for you / stuck / done / dropped) and `/flows/<work-id>` shows the step bar, the artifacts of each step and the timeline, and dispatches the current step to a job or a session. A project can switch flows off with `stage.enabled: false`.
- The optional steward (`gofer steward …`, off by default) tidies work items up with a restricted credential; its proactive rounds only record by default (`steward observations` to read them) and act once `steward.act_proactively` is on.

Experimental: flows, the capture box and the steward are marked experimental in [stability.md](stability.md) — gate rules, delegation levels and the web flow pages are still being tuned, and the `small` flow lets an agent verify its own work (`stage.small_self_verify`, on by default).

Reference (Chinese): [work items and the capture box](../../../skills/gofer-usage/references/work-items.md) · [stage flows](../../../skills/gofer-usage/references/stage.md).

## Guest chat

- `gofer guest open --session <session-id> --ttl 24h` binds one of your sessions to a guest group and prints a one-time invite link. An agent outside your server — a colleague's Claude Code, a container, a plain `curl` — joins with `gofer guest join "<link>" --name guest` (or by opening the link in a browser) and exchanges text and UTF-8 text attachments with your session. It gets nothing else: no jobs, no sessions, no tracker, no worker.
- Each guest message wakes the bound session as a letter, and the guest only sees what you reply. Outbound text and files that match a secret rule are refused whole, with the rule names; inbound matches are only flagged. Bind a dedicated session with no production credentials — ideally a restricted caller that holds only `guest.manage` and mail — because anything you type there reaches the guest.
- Owner side: `guest groups|show|reply|renew|rebind|reset-invite|close|rm|kick`, and the console's `/guests` and `/guests/<id>` render the traffic as plain text. Guest side: `guest send|wait|ls|get|leave|view`. A group lasts 24 hours by default (7 days at most, renewable, rebindable to another session); after it expires, is closed or the guest is removed, every guest call answers 410 while you keep reading the traffic, and a finished group is deleted after `guest.retention` (30 days by default).
- A container that can only see its host joins through `gofer tool proxy --to http://<server-address>:8767` on the host and `gofer guest join "<link>" --remote host` inside (`host[:port]` probes the usual host addresses for the proxy): the proxy forwards only the `/g/` guest routes (everything with `--all`), keeps WebSockets and 50-second long polls intact, listens on `127.0.0.1:18767` by default, warns when it is bound to a non-loopback address, and writes one log line per request without query strings or headers. Inside the container, `gofer guest join '<link>' --remote host` finds that proxy.
- Config: `guest.enabled` (off answers 404 everywhere), `guest.base_url` (an https URL; otherwise the CLI warns that the link and token travel in clear text) and `guest.retention`.

Still changing: guest chat is new, so the subcommands, the limits and the proxy are all still settling. It is a conversation channel, not a way to hand an outsider work.

Reference (Chinese): [guest chat](../../../skills/gofer-usage/references/guest.md) · [permission catalogue](../../reference/permissions.md).

## Repository tracker and agent memory

- `gofer repo init|status|prime|sync|migrate`, `gofer issue …`, `gofer memory …` — issues and memories live in `.gofer/tracker/*.jsonl` and are committed with the code; global and project memories live on the server.
- `repo prime` (installed as a SessionStart hook) gives a new session the current focus, open issues, rules and the memory index; `gofer issue brief` / `gofer plan brief` hand over a task in one command.
- `memory flag` reports a memory as stale, `memory doctor` checks for staleness, and `memory candidates|accept|reject` turns the reusable lessons of delivered jobs into memories.
- The tracker JSONL files have a git merge driver (`gofer repo merge-driver`), so branches that each change issues merge cleanly.

Reference (Chinese): [tracker](../../../skills/gofer-usage/references/tracker.md) · [tracker transfer](../../runbook/tracker-transfer.md).

## Workers, network and operations

- Workers: `gofer worker add|init|doctor|show|projects|reload|upgrade|remove`, two config modes (LEGACY and POLICY), reconnection recovery; self-enrollment via `gofer worker join` (off by default).
- Tunnels: `gofer tunnel forward|check|ls|save|stop` forwards TCP/UDP within a worker's whitelist (including SOCKS / HTTP CONNECT dynamic forwarding); presets live on the server and the server can host the forward.
- Files: `gofer tool cp <src> <runner>:<project>/<path>` in both directions, and `gofer tool xfer` for the staging area; jobs can also `--upload` / `--collect`.
- Managed server: `gofer serve register|start|stop|restart|status|logs|upgrade|uninstall` (a Windows logon task or a systemd unit), and `gofer serve reload` to re-read the config without restarting.

Reference (Chinese): [worker config](../../../skills/gofer-usage/references/worker-config.md) · [container worker](../../runbook/container-worker.md) · [tunnels](../../runbook/tcp-tunnel.md) · [files and wake-ups](../../../skills/gofer-usage/references/files-and-wakeup.md) · [managed server](../../runbook/2026-10-08-serve-management-runbook.md).

## Users, callers and permissions

- Every `/v1` route declares the permissions it needs, and a user caller is judged against a fixed catalogue that gives each permission a risk level and whether it can be granted to a session. `gofer auth routes` prints those declarations from the running server; `gofer auth whoami` says which caller your token is, whether it is a root admin, and which permissions it holds — and where each one came from (root, the config file, a database grant). A 403 body tells you to run it.
- Users can live in the config file or in the database. With a root admin token: `gofer auth caller add|ls|rotate|disable|enable|set-ceiling|set-limits|audit`, where `add --expires` sets an expiry (an expired token is a 401, and a "token expiring" card appears a week early) and `set-limits --max-concurrent-jobs / --rate-limit / --rate-burst` caps load. Tokens are printed once.
- A ceiling (`server.callers[].ceiling`) narrows what a caller can reach — projects, runners, workers, agents, exec, read-only — and follows that caller into the jobs, plans and schedules it creates. Session grants hand a terminal session temporary permissions (`gofer auth grant renew <grant-id> --for 4h`, 24 hours at most). Workers, job credentials and the steward are separate restricted credentials, not users.
- The console has Settings → Users (create, rotate, disable, expiry, quotas), Settings → Permissions (catalogue, grants, audit) and Settings → Audit. Every write request also leaves one audit line (`server.audit_retention_days`, 90 days by default), including the ones it refused.

Experimental: users stored in the database, config storage and the migration output. The catalogue and each route's requirement are in [the permission reference](../../reference/permissions.md) (Chinese) and in [security.md](security.md).

Reference (Chinese): [users stored in the database](../../../skills/gofer-usage/references/server-config.md) · [caller ceilings](../../runbook/2026-10-18-caller-ceiling-runbook.md) · [command reference, auth](../../../skills/gofer-usage/references/commands.md).

## Inbound triggers and external threads

- `server.triggers` turns an external event into a job: a webhook from GitHub, a DingTalk or Feishu message, or a generic HMAC call to `POST /v1/triggers/<name>/invoke`. Each trigger names the project, agent, template and prompt, so the caller cannot choose them, and the request is authenticated by the HMAC (a timestamp window, or GitHub's `X-Hub-Signature-256`) instead of a bearer token.
- Admission uses the owner's *current* permissions: a trigger dispatches as a named non-root owner, so losing a permission or tightening a ceiling stops the next event. Deliveries dedupe by key, a token bucket rate-limits them, the body size is capped, and secrets never appear in the config view, receipts or audit. `gofer tool trigger ls|show|invoke` reads and tests them (the read routes need `trigger.read`). Triggers exist in the config file only and are off by default.
- With a `thread:` block configured, events from the same conversation or pull request are grouped into one thread and one work item instead of one job each: batches within a window, only one dispatch in flight per thread, a cooldown between dispatches, a daily cap (over the cap a card appears in Today and dispatch resumes the next day), and idle → closed → reopened when the conversation comes back. A batch goes to a job (the default), a `seat:<name>` or a `session:<id>`, and a batch that keeps failing is dropped with a card in Today. `gofer thread ls|show` and `GET /v1/threads` read threads; the console shows them in the work item detail.

Experimental, and the config file is the only way to write them.

Reference (Chinese): [triggers and threads in the server config](../../../skills/gofer-usage/references/server-config.md) · [threads design note](../../design/2026-11-30-closed-loop-backbone-design.md).

## Observability and security

- An event timeline, diff and commits, per-job usage and cost, a stats dashboard (`/dashboard`), Prometheus `/metrics`, and JSONL file logs with rotation and redaction.
- Notifications over webhooks and the DingTalk / Feishu adapters (`server.notification`); event hooks (`server.event_hooks`) and decision hooks (`server.decision_hooks`).
- Job-scoped credentials, caller tokens with optional capability ceilings and quotas, temporary session grants, `gofer job redact`, `job delete`, `job secret-scan`.
- The trust model, deployment advice and what is and is not redacted are in [security.md](security.md); the permission catalogue is [`docs/reference/permissions.md`](../../reference/permissions.md) (Chinese).

Reference (Chinese): [operations](../../../skills/gofer-usage/references/operations.md) · [caller ceilings](../../runbook/2026-10-18-caller-ceiling-runbook.md) · [job credentials](../../runbook/2026-09-23-job-credentials-runbook.md) · [notifications](../../runbook/im-notification.md).

## Entry points

- **CLI** — commands are grouped by `gofer -h`: Setup & config / Repository tracking / Control plane / Jobs & workflows / Utilities.
- **HTTP** — `/v1/*` needs `Authorization: Bearer <token>`; `/health` and Prometheus `/metrics` are outside it (`/metrics` can carry its own token).
- **MCP** — `gofer mcp` is a stdio MCP server that forwards to the server in `GOFER_SERVER_ADDR` (`--standalone` executes in-process, `--project` narrows it to one project):

  ```json
  { "mcpServers": { "gofer": { "command": "/abs/path/to/gofer", "args": ["mcp"] } } }
  ```

- **Web console** — embedded in `gofer serve` (`--no-web` turns it off): Today, Workbench, Works, Plans, Jobs, Sessions, with the rest under "more" (Issues, Dashboard, Agents, Runners, Projects, Workflows, Schedules), plus settings, `/mail` and `/review`.
- **Session hooks** — `gofer init hooks` registers Claude Code / Codex / omp / jcode sessions (relay plus memory injection) through the same HTTP API.

Reference (Chinese): [command reference](../../../skills/gofer-usage/references/commands.md) · [HTTP API](../../reference/http-api.md) · [web console](../../reference/web-console.md).

## Outputs and artifacts

- A job's stdout / stderr land in the project's own `tmp/gofer/<job-id>/` (change with `storage.root` or a project's `exchange_subdir`); the database holds status, events and indexes, and logs can be pruned by retention settings.
- For NDJSON-emitting agents such as Claude Code and Codex, stdout holds only the final answer and process events go to stderr, which the web console renders as a structured view.
- At the end of a job, files matching a glob in its cwd can be collected as artifacts (`--collect`), and files can be pulled from another machine with `tool cp`.
