package trigger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// ThreadQueue is the intake of the external-thread scheduler (satisfied by
// *thread.Scheduler): it queues one event on a thread and arms its dispatch. duplicate
// reports an event already queued under the same DedupKey.
type ThreadQueue interface {
	Enqueue(threadID string, ev jobstore.ThreadEvent) (stored jobstore.ThreadEvent, duplicate bool, err error)
}

// SetThreadQueue wires the scheduler intake. Without it (or for a trigger with no `thread:`
// block) every event starts a job as before.
func (e *Engine) SetThreadQueue(q ThreadQueue) { e.threads = q }

// threader is implemented by every adapter: it resolves one key placeholder from the
// delivery and words the delivery as a thread event.
type threader interface {
	// threadRef returns the text of a key placeholder; ok=false when the delivery does not
	// carry it (or it is empty).
	threadRef(tc config.TriggerConfig, req TriggerRequest, ref string) (string, bool)
	// threadEvent returns the event kind and a one-line summary of the delivery. vars are
	// the already resolved input.vars.
	threadEvent(tc config.TriggerConfig, req TriggerRequest, vars map[string]string) (kind, summary string)
}

const (
	maxThreadSummaryBytes = 1000
	maxThreadTitleRunes   = 80
	// threadHealAfter is how old a thread without a work item must be before a later event
	// creates the item (the first event's creator may have died between the two writes).
	threadHealAfter = time.Minute
)

// renderThreadKey fills the {{ref}} placeholders of the key template. ok=false when the
// template is empty or any placeholder cannot be resolved: the delivery then does not
// belong to a thread.
func renderThreadKey(tmpl string, resolve func(ref string) (string, bool)) (string, bool) {
	if strings.TrimSpace(tmpl) == "" {
		return "", false
	}
	ok := true
	out := config.ReplaceThreadKeyRefs(tmpl, func(ref string) string {
		v, found := resolve(ref)
		v = cleanLine(v)
		if !found || v == "" {
			ok = false
			return ""
		}
		return v
	})
	out = strings.TrimSpace(out)
	if !ok || out == "" {
		return "", false
	}
	if len(out) > config.MaxThreadKeyBytes {
		sum := sha256.Sum256([]byte(out))
		out = truncBytes(out, config.MaxThreadKeyBytes-33) + "~" + hex.EncodeToString(sum[:])[:32]
	}
	return out, true
}

// toThread routes a delivery of a trigger with a `thread:` block into its thread: find or
// create the thread (and, for a new one, its work item), then queue the event. handled=false
// means the delivery does not belong to a thread (no queue wired, key not resolvable) and
// the caller submits a job as for any other trigger.
func (e *Engine) toThread(tc config.TriggerConfig, req TriggerRequest, ad adapter, vars map[string]string, out *Result) (handled bool, err error) {
	if tc.Thread == nil || e.threads == nil || e.store == nil {
		return false, nil
	}
	th, ok := ad.(threader)
	if !ok {
		return false, nil
	}
	key, ok := renderThreadKey(tc.ThreadKeyTemplate(), func(ref string) (string, bool) { return th.threadRef(tc, req, ref) })
	if !ok {
		slog.Info("trigger.thread_key_unresolved", "event", "trigger.thread_key_unresolved", "trigger", tc.Name)
		return false, nil
	}
	kind, summary := th.threadEvent(tc, req, vars)
	t, created, err := e.store.GetOrCreateThread(jobstore.Thread{Source: tc.Name, ExternalKey: key, ProjectKey: strings.TrimSpace(tc.Project), Owner: tc.Thread.ThreadOwner()})
	if err != nil {
		return false, err
	}
	if t.Owner != tc.Thread.ThreadOwner() {
		// A reload changed the owner: the next batch goes to the configured one.
		if err := e.store.UpdateThreadOwner(t.ID, tc.Thread.ThreadOwner()); err != nil {
			return false, err
		}
	}
	if t.WorkItemID == "" && (created || time.Since(time.Unix(t.CreatedAt, 0)) > threadHealAfter) {
		if err := e.attachWorkItem(tc, t, key, summary); err != nil {
			return false, err
		}
	}
	payload, _ := json.Marshal(map[string]any{"vars": vars})
	ev := jobstore.ThreadEvent{Kind: kind, Summary: summary, Payload: string(payload), DedupKey: req.ExternalEventID}
	_, dup, err := e.threads.Enqueue(t.ID, ev)
	if err != nil {
		return false, err
	}
	out.ThreadID = t.ID
	out.Duplicate = dup
	return true, nil
}

// attachWorkItem creates the work item of a new thread, links it and records where it came
// from.
func (e *Engine) attachWorkItem(tc config.TriggerConfig, t jobstore.Thread, key, summary string) error {
	lang := i18n.Auto()
	if cfg := e.config(); cfg != nil {
		lang = cfg.LanguageFor(tc.Project)
	}
	title := truncRunes(strings.TrimSpace(summary), maxThreadTitleRunes)
	if title == "" {
		title = tc.Name + " " + key
	}
	by := "trigger:" + tc.Name
	w, err := e.store.CreateWorkItem(jobstore.WorkItemInput{
		Title: title, ProjectKey: strings.TrimSpace(tc.Project), Source: jobstore.WorkOriginAuto, By: by,
		Note: i18n.T(lang, "thread.journal.created", "source", tc.Name, "key", key),
	})
	if err != nil {
		return fmt.Errorf("create thread work item: %w", err)
	}
	if err := e.store.UpdateThreadWorkItem(t.ID, w.ID); err != nil {
		return err
	}
	if _, err := e.store.AddWorkLink(w.ID, jobstore.WorkLinkThread, t.ID, by); err != nil {
		return err
	}
	return nil
}

// ---- adapters -------------------------------------------------------------------------

func (genericAdapter) threadRef(_ config.TriggerConfig, req TriggerRequest, ref string) (string, bool) {
	v, ok := lookup(ref, req)
	if !ok {
		return "", false
	}
	s, err := stringify(v)
	return s, err == nil
}

func (genericAdapter) threadEvent(tc config.TriggerConfig, _ TriggerRequest, vars map[string]string) (string, string) {
	names := make([]string, 0, len(vars))
	for k := range vars {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		parts = append(parts, k+"="+truncBytes(cleanLine(vars[k]), 300))
	}
	s := strings.Join(parts, "; ")
	if s == "" {
		s = tc.Name
	}
	return "event", truncBytes(s, maxThreadSummaryBytes)
}

func (githubAdapter) threadRef(_ config.TriggerConfig, req TriggerRequest, ref string) (string, bool) {
	field, ok := strings.CutPrefix(ref, "github.")
	if !ok {
		return "", false
	}
	v := githubVar(field, req)
	return v, v != ""
}

func (githubAdapter) threadEvent(_ config.TriggerConfig, req TriggerRequest, _ map[string]string) (string, string) {
	ev := githubVar("event", req)
	if a := githubVar("action", req); a != "" {
		ev += "." + a
	}
	var b strings.Builder
	b.WriteString(ev)
	if r := githubVar("repository", req); r != "" {
		b.WriteString(" " + r)
		if n := githubVar("number", req); n != "" {
			b.WriteString("#" + n)
		}
	}
	for _, f := range []string{"title", "sender", "url"} {
		if v := cleanLine(githubVar(f, req)); v != "" {
			if f == "sender" {
				b.WriteString(" by " + v)
			} else {
				b.WriteString(" " + v)
			}
		}
	}
	return ev, truncBytes(cleanLine(b.String()), maxThreadSummaryBytes)
}

func (dingtalkAdapter) threadRef(tc config.TriggerConfig, req TriggerRequest, ref string) (string, bool) {
	return imThreadRef(dingtalkNormalize, tc, req, ref)
}

func (dingtalkAdapter) threadEvent(tc config.TriggerConfig, req TriggerRequest, _ map[string]string) (string, string) {
	return imThreadEvent(dingtalkNormalize, tc, req)
}

func (feishuAdapter) threadRef(tc config.TriggerConfig, req TriggerRequest, ref string) (string, bool) {
	return imThreadRef(feishuNormalize, tc, req, ref)
}

func (feishuAdapter) threadEvent(tc config.TriggerConfig, req TriggerRequest, _ map[string]string) (string, string) {
	return imThreadEvent(feishuNormalize, tc, req)
}

func imThreadRef(norm imNormalizer, tc config.TriggerConfig, req TriggerRequest, ref string) (string, bool) {
	field, ok := strings.CutPrefix(ref, "im.")
	if !ok {
		return "", false
	}
	env, ignore, err := imEnvelope(norm, tc, req)
	if err != nil || ignore != "" {
		return "", false
	}
	v := envelopeField(env, field)
	return v, v != ""
}

func imThreadEvent(norm imNormalizer, tc config.TriggerConfig, req TriggerRequest) (string, string) {
	env, _, _ := imEnvelope(norm, tc, req)
	who := env.SenderName
	if who == "" {
		who = env.SenderID
	}
	text := truncBytes(cleanLine(env.Text), maxThreadSummaryBytes)
	if who != "" {
		text = who + ": " + text
	}
	return "message", text
}

// ---- small text helpers ---------------------------------------------------------------

// truncBytes cuts s to at most n bytes on a rune boundary.
func truncBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func truncRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}
