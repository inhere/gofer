package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runHookAgyCLI(t *testing.T, stdinBody string, extraArgs ...string) (string, int) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = inW.WriteString(stdinBody)
	_ = inW.Close()

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	prevIn, prevOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	t.Cleanup(func() {
		os.Stdin, os.Stdout = prevIn, prevOut
		_ = inR.Close()
		_ = outR.Close()
	})

	app := NewApp("test")
	args := append([]string{"hook", "agy"}, extraArgs...)
	code := app.Run(args)
	_ = outW.Close()
	os.Stdin, os.Stdout = prevIn, prevOut
	out, _ := io.ReadAll(outR)
	return strings.TrimSpace(string(out)), code
}

func TestHookAgyCLIDispatchStrictProtoJSON(t *testing.T) {
	t.Setenv("GOFER_JOB_ID", "")
	t.Setenv("GOFER_MESSENGER", "")
	t.Setenv("GOFER_CONFIG_DIR", t.TempDir())

	t.Run("inside job bypass emits valid empty JSON", func(t *testing.T) {
		t.Setenv("GOFER_JOB_ID", "job-999")
		out, code := runHookAgyCLI(t, `{"conversationId":"c1","hookEventName":"SessionStart"}`)
		if code != 0 || out != "{}" {
			t.Fatalf("code=%d out=%q, want 0 and {}", code, out)
		}
	})

	t.Run("PreInvocation invocationNum>0 emits {} without hitting hub", func(t *testing.T) {
		hits := 0
		stubAuthServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			http.Error(w, "unexpected call", http.StatusInternalServerError)
		}))
		out, code := runHookAgyCLI(t, `{"conversationId":"c1","cwd":"/proj","hookEventName":"PreInvocation","invocationNum":2}`)
		if code != 0 || out != "{}" || hits != 0 {
			t.Fatalf("code=%d out=%q hits=%d", code, out, hits)
		}
	})

	t.Run("PreToolUse emits allow", func(t *testing.T) {
		out, code := runHookAgyCLI(t, `{"conversationId":"c1","cwd":"/proj","hookEventName":"PreToolUse"}`)
		if code != 0 || out != `{"decision":"allow"}` {
			t.Fatalf("code=%d out=%q", code, out)
		}
	})

	t.Run("SessionStart injects context via injectSteps", func(t *testing.T) {
		stubAuthServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/sessions" {
				// Empty topic triggers TopicReminder injection on SessionStart.
				_, _ = w.Write([]byte(`{"session_id":"c1","agent":"agy","state":"idle","relay_mode":"off"}`))
				return
			}
			http.Error(w, "not found", http.StatusNotFound)
		}))
		out, code := runHookAgyCLI(t, `{"conversationId":"c1","cwd":"/proj","hookEventName":"SessionStart"}`)
		if code != 0 {
			t.Fatalf("code=%d out=%q", code, out)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("invalid json %q: %v", out, err)
		}
		if len(doc) != 1 || doc["injectSteps"] == nil {
			t.Fatalf("SessionStart output = %q, want only injectSteps", out)
		}
	})

	t.Run("Stop blocked emits decision=continue and reads agy transcript", func(t *testing.T) {
		tr := filepath.Join(t.TempDir(), "transcript.jsonl")
		if err := os.WriteFile(tr, []byte(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","content":"All done."}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var sawMsg string
		stubAuthServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/sessions/c1/heartbeat":
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if s, ok := body["last_message"].(string); ok {
					sawMsg = s
				}
				_, _ = w.Write([]byte(`{"session_id":"c1","agent":"agy","state":"idle","relay_mode":"on","wait_reason":"explicit"}`))
			case "/v1/sessions/c1/turns":
				_, _ = w.Write([]byte(`{"id":"dec-1","status":"pending"}`))
			case "/v1/sessions/c1/turns/dec-1":
				_, _ = w.Write([]byte(`{"outcome":"answered","decision":{"id":"dec-1","answer":"continue please","answered_by":"alice"}}`))
			default:
				http.Error(w, "not found", http.StatusNotFound)
			}
		}))
		payload := `{"conversationId":"c1","cwd":"/proj","transcriptPath":` + mustJSONString(tr) + `,"hookEventName":"Stop","terminationReason":"NO_TOOL_CALL"}`
		out, code := runHookAgyCLI(t, payload, "--wait", "30")
		if code != 0 {
			t.Fatalf("code=%d out=%q", code, out)
		}
		if sawMsg != "All done." {
			t.Errorf("hub last_message = %q, want %q", sawMsg, "All done.")
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("invalid json %q: %v", out, err)
		}
		if len(doc) != 2 || doc["decision"] != "continue" || !strings.Contains(doc["reason"].(string), "continue please") {
			t.Fatalf("Stop output = %q, want decision=continue + reason", out)
		}
	})

	t.Run("Stop non-normal terminationReason releases with empty decision", func(t *testing.T) {
		out, code := runHookAgyCLI(t, `{"conversationId":"c1","cwd":"/proj","hookEventName":"Stop","terminationReason":"ERROR"}`)
		if code != 0 || out != `{"decision":""}` {
			t.Fatalf("code=%d out=%q, want {\"decision\":\"\"}", code, out)
		}
	})
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
