package job

import (
	"slices"
	"sort"
	"time"

	"github.com/inhere/gofer/internal/runner"
)

// AgentBrief is job's local typed agent capability (key + interactive), the
// worker-reported detail the G2 admission gate (config.go) needs to judge an
// agent's interactive-only-ness against the WORKER's OWN definition rather than
// the host's (tools-c9v — same federation reasoning as Projects/Agents below:
// the worker's identically-named agent can differ, or not even exist, on the
// host). Mirrors wsproto.AgentBrief but is redeclared here — and only carries
// the fields G2 actually gates on — so the job package never imports
// wshub/wsproto (G022).
type AgentBrief struct {
	Key         string
	Interactive bool
	Batch       bool
}

// RejectedProject is one project a worker could NOT apply from the pushed policy: its
// host_path maps to none of that machine's roots (reason "path_outside_roots"), so the
// worker does not serve it and a job dispatched for it fails on arrival. It is the
// worker's own report (wsproto.AppliedRejection), restated here so the job package
// never imports wsproto (G022).
type RejectedProject struct {
	Key    string
	Reason string
}

// WorkerCandidate is the neutral, point-in-time snapshot selectWorker scores. It
// is populated by the commands layer from the hub registry (see
// commands.hubWorkerSelector) so the job package never imports wshub.
type WorkerCandidate struct {
	WorkerID string
	Labels   []string
	// Projects / Agents are the capability keys the worker reported on register
	// (authoritative, P1). They carry the worker's own view of what it can run so
	// the host can validate/filter against it without importing wshub.
	Projects []string
	Agents   []string
	// AgentCaps is the worker-reported typed agent capability list (P2 register),
	// keyed the same as Agents. nil on an old worker that predates agent_caps
	// (or on the local runner, which never populates this field) — the G2 gate
	// must fall through unchanged in that case, not reject.
	AgentCaps []AgentBrief
	// InteractiveProjects is the worker's effective project policy. A nil slice
	// means the worker did not report this capability.
	InteractiveProjects []string
	ProtocolVersion     int
	ProtocolKnown       bool
	InFlight            int
	PtyCapable          bool
	// Draining is true while the worker is upgrading itself: it finishes what it runs
	// but takes no new job, so label selection skips it.
	Draining bool
	// HeartbeatAge is the time since the worker's most recent inbound frame
	// (smaller = fresher). A candidate older than workerStaleAfter is excluded.
	HeartbeatAge time.Duration
	// PolicyPending is true when the worker negotiated server-side policy push (P3 T4)
	// and the hub pushed a policy rev the worker has not yet reported applied. It NEVER
	// adds a rejection: a pending worker is still running its previous, fully valid config
	// and dispatch keeps working, so admission uses it ONLY to swap in a clearer error
	// message when the requested project happens not to be in the reported caps yet.
	PolicyPending bool
	// PolicyRejected lists the projects the worker's most recent policy apply could NOT
	// apply, with the worker's own reason. Such a project is not runnable there: the
	// worker either does not know the key at all or — when it injects its built-in
	// `default` over a rejected `default` — resolves it to a DIFFERENT directory, so a
	// dispatch gets a misleading allowlist error on arrival. Admission refuses it up
	// front with this reason instead (gofer-l1kn).
	PolicyRejected []RejectedProject
	// PolicyRev/AppliedRev are the pushed/applied revs (diagnostics for the message).
	PolicyRev  int64
	AppliedRev int64
}

// WorkerSelector exposes the currently-connected worker candidates for
// label-based auto-selection (D3) and exact worker lookup for admission-time
// capability checks. The commands layer injects a hub-backed implementation;
// Submit only consults it on worker-runner paths, so a nil selector is safe for
// every other runner.
type WorkerSelector interface {
	Candidates() []WorkerCandidate
	Candidate(workerID string) (WorkerCandidate, bool)
}

// SessionCommandSender is an optional transport seam implemented by the live
// worker selector. It keeps job command handling independent from wshub while
// allowing remote say/end requests to use the same job service API.
type SessionCommandSender interface {
	SendSessionCommand(workerID, jobID, cmdID, action, prompt string) error
	IsWorkerOnline(workerID string) bool
}

// SessionSayImageSender is the optional extension of SessionCommandSender that carries
// image blocks in a say (protocol v25). The hub refuses a worker below v25.
type SessionSayImageSender interface {
	SendSessionSay(workerID, jobID, cmdID, prompt string, images []runner.ImageInput) error
}

// workerStaleAfter is the heartbeat freshness threshold: a candidate whose last
// inbound frame is older than this is treated as offline for selection (aligns
// with the C6 observability staleness口径).
const workerStaleAfter = 30 * time.Second

// selectWorker picks one worker that advertises ALL required labels, CAN RUN the
// job (its reported capabilities include project + agent, federation P3/G2) and is
// fresh (HeartbeatAge <= workerStaleAfter), preferring the least loaded then the
// most recently seen (sort in_flight↑ → heartbeat_age↑, D3 load-aware). It returns
// "" when no candidate qualifies (the caller maps that to ErrNoCapableWorker).
//
// project / agent are the job's target capability keys; an empty value disables
// that filter (the caller has nothing to match on — e.g. a remote job that leaves
// the agent to the executor).
func selectWorker(cands []WorkerCandidate, required []string, interactive bool, project, agent string) string {
	ok := make([]WorkerCandidate, 0, len(cands))
	for _, w := range cands {
		if w.HeartbeatAge > workerStaleAfter || w.Draining {
			continue
		}
		if !hasAllLabels(w.Labels, required) {
			continue
		}
		if interactive && !w.PtyCapable {
			continue
		}
		// The worker reports what it can actually run (register-time capability set,
		// P1). A worker that does not carry the project / agent is not a candidate —
		// dispatching to it would only earn a remote rejection.
		if project != "" && !slices.Contains(w.Projects, project) {
			continue
		}
		// A project the worker's policy projection REJECTED is not runnable there even
		// when its advertised caps still carry the key (a POLICY worker injects its
		// built-in `default` over a rejected `default`), so it is no more a candidate
		// than one that never reported the project (gofer-l1kn).
		if project != "" {
			if _, rejected := rejectedProject(w.PolicyRejected, project); rejected {
				continue
			}
		}
		if agent != "" && !slices.Contains(w.Agents, agent) {
			continue
		}
		ok = append(ok, w)
	}
	if len(ok) == 0 {
		return ""
	}
	sort.Slice(ok, func(i, j int) bool {
		if ok[i].InFlight != ok[j].InFlight {
			return ok[i].InFlight < ok[j].InFlight
		}
		return ok[i].HeartbeatAge < ok[j].HeartbeatAge
	})
	return ok[0].WorkerID
}

// hasAllLabels reports whether have contains every label in required (AND
// semantics). An empty required set matches any worker.
func hasAllLabels(have, required []string) bool {
	set := make(map[string]struct{}, len(have))
	for _, l := range have {
		set[l] = struct{}{}
	}
	for _, r := range required {
		if _, ok := set[r]; !ok {
			return false
		}
	}
	return true
}
