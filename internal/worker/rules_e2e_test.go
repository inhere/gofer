package worker_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
	"github.com/inhere/gofer/internal/tracker"
	"github.com/inhere/gofer/internal/worker"
)

// writeRulesAndTracker seeds a checkout with its own `.gofer/RULES.md` and tracker
// memory, so a test can tell which machine's checkout a job read its rules from.
func writeRulesAndTracker(t *testing.T, dir, rulesText, memKey, memText string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gofer", "RULES.md"), []byte(rulesText+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, _, err := tracker.Init(dir, "sample", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateMemories(func(_ []tracker.Memory) ([]tracker.Memory, error) {
		return []tracker.Memory{
			{Key: memKey, Content: memText, UpdatedAt: tracker.Now(), MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestE2EWorkerReadsItsOwnProjectRules (gofer-n6qr): a job dispatched to a worker reads
// the WORKER checkout's `.gofer/RULES.md` and tracker prime, never the server's copy of
// the project; the worker reports the injected refs back so the hub job row and timeline
// show what the job was actually told to obey.
func TestE2EWorkerReadsItsOwnProjectRules(t *testing.T) {
	hubHost := t.TempDir()
	hub := buildHubSideAt(t, hubHost, t.TempDir())
	writeRulesAndTracker(t, hubHost, "SERVER-RULE-TEXT", "server-mem", "SERVER-TRACKER-MEMORY")

	echoBin := testcmd.Path(t)
	opts := workerSideOpts{
		PrepareHost: func(host string) {
			writeRulesAndTracker(t, host, "WORKER-RULE-TEXT", "worker-mem", "WORKER-TRACKER-MEMORY")
		},
		MutateConfig: func(cfg *config.Config) {
			cfg.Agents["echo"] = config.AgentConfig{
				Type: agent.TypeCLIAgent, Command: echoBin, Args: []string{"argv", "{{prompt}}"},
			}
			p := cfg.Projects["alpha"]
			p.AllowedAgents = append(p.AllowedAgents, "echo")
			cfg.Projects["alpha"] = p
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cl, _ := buildWorkerSideJobsOpts(t, hub.ts.URL, opts)
	clientErr := worker.StartClient(t, ctx, cl)
	waitWorkerOnline(t, hub.hub)

	created := createJob(t, hub.ts, job.JobRequest{
		ProjectKey: "alpha", Agent: "echo", Runner: "remote-w1", WorkerID: e2eWorkerID,
		Cwd: ".", Prompt: "do the thing", TimeoutSec: 30,
		PrimeKeywords: []string{"worker-mem"},
	})
	if created.ID == "" {
		t.Fatal("created job has no id")
	}
	final, ok := hub.jobs.Wait(created.ID)
	if !ok {
		t.Fatalf("hub job %s not found", created.ID)
	}
	if final.Status != job.StatusDone {
		t.Fatalf("status = %s (err=%s), want done", final.Status, final.Error)
	}

	// The prompt the agent ACTUALLY received (echoed by the worker's test agent).
	stdout := getLogs(t, hub.ts, created.ID, "stdout")
	for _, want := range []string{"WORKER-RULE-TEXT", "WORKER-TRACKER-MEMORY", "### project:alpha", "### tracker-prime"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("worker-executed prompt is missing %q:\n%s", want, stdout)
		}
	}
	for _, leaked := range []string{"SERVER-RULE-TEXT", "SERVER-TRACKER-MEMORY"} {
		if strings.Contains(stdout, leaked) {
			t.Fatalf("the job read the server checkout's rules (%q):\n%s", leaked, stdout)
		}
	}

	// The hub job row carries the refs the worker actually injected (Outcome report).
	got, ok := hub.jobs.Get(created.ID)
	if !ok {
		t.Fatalf("hub job %s not found", created.ID)
	}
	refNames := map[string]bool{}
	for _, ref := range got.Rules {
		refNames[ref.Name] = true
		if ref.Name == "project:alpha" && len(ref.SHA256) != 64 {
			t.Fatalf("project:alpha ref has no sha256: %+v", ref)
		}
	}
	if !refNames["project:alpha"] || !refNames["tracker-prime"] {
		t.Fatalf("hub row rules = %+v, want project:alpha and tracker-prime reported by the worker", got.Rules)
	}

	// The worker's own job.rules_injected event is mirrored onto the hub timeline with
	// its origin, naming the local rule sources.
	wait.For(t, 5*time.Second, "the worker rules_injected event reaches the hub", func() (bool, any) {
		events, err := hub.jobs.ListJobEvents(created.ID, 0)
		if err != nil {
			return false, err
		}
		for _, ev := range events {
			if ev.Type != job.EventJobRulesInjected {
				continue
			}
			detail := string(ev.Detail)
			if strings.Contains(detail, "project:alpha") && strings.Contains(detail, "tracker-prime") &&
				strings.Contains(detail, "worker:"+e2eWorkerID) {
				return true, nil
			}
		}
		return false, nil
	})

	cancel()
	select {
	case <-clientErr:
	case <-time.After(3 * time.Second):
		t.Log("worker client did not exit promptly after cancel (non-fatal)")
	}
}
