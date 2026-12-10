# Stability, releases and upgrades

gofer is **before 1.0**: the core line — submitting jobs, running them on other machines, accepting the result, logs and usage — is stable, and using it for work you care about is fine. The surroundings are still growing, so **a minor version may still carry an incompatible change**. This page says what you can rely on, what is still moving, and how to upgrade and roll back.

The authority is always the **code and the [CHANGELOG](../../../CHANGELOG.md) (Chinese)**; this page is a current overview, and the two win whenever they disagree.

## Solid enough to build on

This is the trunk. Changes to its interfaces and behaviour go through the CHANGELOG's "changed / removed" sections, and compatibility is preserved wherever it can be:

| Area | What it covers |
|---|---|
| Job lifecycle | Submitting (CLI / HTTP / MCP / web), the state machine, logs and events, diff and commits, usage and cost, cancel / resume / rerun |
| The project / agent / runner triple | Project admission (`allowed_agents` / `allowed_runners` / `allow_exec` / `allow_interactive`), the three agent kinds (cli / acp / exec), the built-in local runner and workers |
| Workers | Registration, dial-in, heartbeat and reconnect recovery (`recovering`), POLICY-mode project distribution and path mapping, `worker doctor` |
| Review and quality gates | `--verify`, `--review` with accept / reject, `--acceptance` / `--scope`, `--hold` |
| Plans and todos | Todo chains (`--after`), dispatch by assignee, `plan run / pause / resume`, asking a person at a decision point (`plan ask` / `decisions` / `answer`) |
| Schedules | Cron, one-off, webhook triggers, parameters and run-now; overlap policy, run limits, prechecks and the rest of advanced scheduling are in the next table |
| Today and the decisions waiting on you | The Today page folds everything waiting on you into one queue: to approve / to answer / to review / to finish / waiting for a reply / plan stuck / your own jobs that failed / letters waiting for an address. Inbox lane rules and card kinds are in the next table |
| Terminal session relay | `init hooks`, `session relay`, `say` / `resume` / `nudge`, the web workbench |
| Repository tracker | `.gofer/tracker/*.jsonl`, `repo prime`, `issue` / `memory`, `issue brief` / `plan brief` |
| Permissions and callers | The permission catalogue and the permission each route needs, `auth whoami` showing where a caller's permissions come from (root / config / database), callers and tokens declared in the config file. Users stored in the database are in the next table |
| Metrics and stats | `/metrics`, `/v1/stats`, the console's stats page |
| Web console and HTTP `/v1` | The pages that are stable: Today, Workbench, Jobs and the review desk, Sessions, Issues and memory, Runners, Agents, Projects, Settings. Work items, flows, mailbox, inbox and workflows are in the next table |
| Operations | Managed server (Windows logon task / Linux systemd), `serve reload` hot reload, remote worker upgrade, tunnels, `tool cp` |

## Experimental, or off by default

Know that it is still evolving before you rely on it: interfaces may change, defaults may be adjusted, and edge cases may not all be covered.

| Area | Where it stands | Heads-up |
|---|---|---|
| **Workflow templates** | Step chains, fan-out / join, sub-workflows, multi-agent comparison with `join: pick`, built-in steps (including range review with `gofer/review-scope` / `gofer/review-check`), `if: always`, rerun of failed steps all work; the template library and the web template wizard are newer | Per-hunk merge and `join: judge` are not done; try comparison and range review on small tasks first |
| **Leader rounds** | Opt-in per plan (off by default): a member reaching a terminal state wakes the leader to comment or dispatch more work, with a round limit; with `leader.wake_on: exceptions` it only wakes on a member's exception or the plan's last item; the leader **cannot** accept / reject | Only turn it on for agents you trust; an `@agent` in a *person's* comment really does dispatch a job |
| **Mailbox** | `session mail` to send / read / reply, web `/mail`, the deliverer and retention are all in place; addresses support `session:` / `topic:` / `job:` / `path:` / `agent:` / `seat:` / `team:` | Delivery depends on what the recipient can do (hook injection, ACP `job say`, typing into a terminal), so not every path is instant; a letter that cannot be delivered lands in "needs assignment" |
| **Delivery state** | Job-finished notifications, session outbound messages, seat scheduled messages, team routing, mailbox, the "waiting on you" cards and scheduled delivery all append `delivery_state` (`queued` / `sent` / `consumed` / `unknown` / `failed`); only `consumed` shows as "delivered" | Some channels cannot prove the other side started working, so they stay at `sent` / `unknown`; each channel keeps its original status fields, so scripts keep working |
| **Decision hooks** | `server.decision_hooks` D1 (`job.submit` before submit, `job.deliver` before delivery) is in place and can only veto or tighten | D2 (auto-answering ACP interactions) and D3 (auto-answering session authorisation) are not done; a hook error counts as a veto, so do not rely on it as a safety net |
| **Delivery (`job deliver`)** | Merge / push / PR are all usable | `push` is irreversible — pair it with `--hold` and a person's approval; a worktree created in a container has trouble running git on the host |
| **Capture box and steward** | Quick capture and dispatch, explicitly created work items, sessions reporting progress and the steward are all in place; work items are no longer created automatically per session, and old auto items can be archived with `work archive-auto` | The steward is off by default (it spends model quota); proactive rounds only record by default (`steward observations` to read them) and act once `steward.act_proactively` is on; the tidier needs a machine with a read-only CLI agent installed |
| **Work item stage flows** | Two flows, `feature` (design → review → plan → doing → verify → done) and `small` (doing → verify → done); gates look only at stored facts and git; each round injects the current step into terminal / ACP sessions; delegation levels `record` / `remind`, flow cards in "waiting on you", web `/flows` list and detail pages | Gate rules and delegation levels are still being tuned; the verify step waits for a person when no check command is configured, and with `stage.verify_cmd` / `.gofer/stage.yaml` it counts against the commit the flow was opened on; an agent can self-verify the `small` flow (`stage.small_self_verify`, on by default) — turn it off if you mind |
| **Seats (resident sessions)** | A long-lived session gets a stable identity (name, purpose, charter, current bound session and history); the charter is injected at every SessionStart, `seat open` prints the command that returns to it, the workbench has the roster; a `--hosted` persistent session does not end when idle | The roster, `seat schedule` messages and the flow step shown in the roster are all new; a hosted session needs a worker at protocol ≥ v32; `job end` before you leave, a long session keeps holding its working directory |
| **Teams** | One leader seat plus member seats in one project; letters are routed by deterministic rules and recorded in a ledger (loop protection, idempotent dedupe, an ACP leader picks letters up merged), `team eval` records an evaluation each round, `/team` shows members and a timeline | Still evolving: three rounds without an evaluation in a row, every member offline, or a letter that needs forwarding all raise a "waiting on you" card; teams complement plans and review, they do not replace them |
| **Inbox / "waiting on you"** | `server.inbox` rules sort things into "needs you" and "just so you know"; read / clear / restore are recorded per caller; write actions on a card carry a state fingerprint, so a card whose state has moved on refuses the action and refreshes | Rules and card kinds are still being added; the first column of the Today page (needs you) is stable, the inbox breakdown and its rules are not |
| **Users and config in the database** | A root admin adds users, issues and rotates tokens, disables and enables, sets ceilings and quotas in the web or CLI, with an audit trail; the `config_store` marker stores projects / agents / runners etc. in the database; `config migrate` / `config export` and offline repair (`config store rebuild --offline`, `config doctor --offline`, `auth caller repair --offline`) | Database users, config storage and the migration output are still being tuned; fields that execute commands (hooks, triggers, `verify`) stay in the file; back up the config and the database first |
| **Inbound triggers and external threads** | `server.triggers` dispatches constrained jobs on events (HMAC plus a time window, admission by the owner's current permissions, idempotent dedupe, rate limiting, audit), with generic / github / DingTalk / Feishu providers; with `thread:` configured, events from the same conversation / PR land in one thread and work item (batching, single in flight, cooldown, daily cap) | Triggers are off by default and only the config file can write them; thread batching and give-up rules are still being tuned, and exceeding a limit or failing repeatedly raises a "waiting on you" card |
| **Advanced scheduling** | Overlap policy, maximum runs, auto-pause after consecutive failures, prechecks (`precheck`), cross-run context, patrol receipts (`skip`), a seat as delivery target — all in place | Fields may be added or changed at any time; a precheck needs the `schedule.precheck` permission (root admin only by default) and cannot be set for a schedule that targets a remote runner; a receipt is only recognised from `gofer_submit_result`, never inferred from the reply text |
| **Job diagnosis, per-turn transcripts and process control** | `job diagnose` answers in one line why a job ended (termination reason, resume chain and the earliest failing job, timeline), `job transcript` reads a long record turn by turn; processes a job starts end with the job unless `--allow-detach` lets them go | The termination-reason enum and its evidence are still filling out; a detached process is not tracked and does not expire, so stopping leftovers and freeing ports is on you, and it cannot be combined with `--worktree` |
| **Session permission tiers and directory locks** | An ACP session can be submitted with `auto` / `ask` / `strict` (only ever stricter than the project policy); while it waits for you it releases the working-directory lock by default and takes it back before the next turn (`--keep-dir-lock` keeps it) | `ask` needs a supporting agent and a worker at protocol ≥ v31; the lock behaviour is still being tuned — if a job is stuck on a lock, look at the holder in `job show` |
| **Caller ceilings** | Covered for submission and routing decisions | Known gaps: aggregation and counting (today / stats / digest), `/v1/ws` topic filtering, and long-lived connections opened before a ceiling was tightened |
| **Sandbox / multi-user** | None | Neither a container sandbox runner (one-off container, no network by default) nor a separate OS account per agent exists. Isolation today is the directory lock, worktrees and container workers |

Not sure which tier something is in? Look at `gofer <command> -h`, and at the CHANGELOG entry where it first appeared.

## Versions and compatibility

- Version numbers follow semantic versioning. **Before 1.0 a minor version may contain an incompatible change**; each such change is listed in the CHANGELOG's "changed / removed" sections, which are worth a skim before you upgrade.
- There is no permanent compatibility layer: a compatible branch that must stay is marked `// DEPRECATED(v<version it appeared>): remove in v<+3>` in the code and noted in the docs, then removed a few versions later. Paths nobody uses — old aliases, rollbacks to pre-release behaviour — are simply dropped.
- The database is SQLite and schema changes go through incremental migrations. Upgrading needs no manual step; when you **roll back**, data written by the newer version is ignored by the older one (it stays in the database).
- Server and worker speak a protocol with a version: when a worker is too old the server refuses the requests it cannot serve (the error names the protocol requirement), so upgrade workers together with the server.

## Three ways to install

| How | Web console | When |
|---|---|---|
| Release package (`eget install inhere/gofer`, the GitHub Releases archive) | **Yes** (embedded) | Normal use; recommended |
| `go install github.com/inhere/gofer/cmd/gofer@latest` | **No** (the console shows a placeholder page) | You only want the CLI / API / MCP, or bring your own frontend |
| Build from source (`make web build`) | Yes | You are changing gofer itself |

All three produce the same CLI binary; only the embedded frontend differs.

## Upgrading

**Managed server (recommended)**

- Web: Settings → About → check for updates → update. The server drains first (running jobs finish; jobs submitted meanwhile stop at `paused_for_update`), then swaps the binary and restarts, and rolls back automatically if that fails.
- CLI: `gofer serve upgrade --binary <new binary>` (`--drain-timeout` controls how long it waits to drain), then `gofer serve upgrade status` for the result.
- Config only, no new binary: `gofer serve reload` (hot reload; keys that need a restart, such as runner instances or retention on/off, are reported).

**Workers**

- `gofer worker upgrade <worker-id>`: when the worker has the same os / arch as the server, the server's own binary is used; otherwise it fetches that platform's release archive from its download source (`server.update`). `--file <path>` uploads a binary directly, `--source` / `--version` pick the source and version; it drains, hands over and rolls back on failure. `--force` does not wait for running jobs.

**Processes you started yourself**

Stop it (`gofer serve stop`, or Ctrl+C), swap the binary, start it again; the config does not change.

## Rolling back

- Keep the previous binary: on a managed server, `gofer serve upgrade --binary <old binary>` swaps back; on a worker, `gofer worker upgrade <id> --file <old binary>`.
- The upgrade executor itself rolls back: when the new binary does not start or fails to register, it returns to the old one and records the outcome (`gofer serve upgrade status`).
- The config is plain text and upgrading does not touch it; if you broke it, edit it back and `gofer serve reload`.
