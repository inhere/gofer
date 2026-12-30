package job

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/inhere/gofer/internal/config"
)

// answeredByHookPrefix marks an interaction answered by a D2 decision hook.
const answeredByHookPrefix = "hook:"

// noRejectFallbackMsg explains why a reject (or on_error: deny) fell back to ask.
const noRejectFallbackMsg = "no explicit non-persistent reject option; falling back to ask"

// interactionHookInput is the job.interaction stdin payload (version 1).
type interactionHookInput struct {
	Version     int                   `json:"version"`
	Point       string                `json:"point"`
	Hook        string                `json:"hook"`
	Mode        string                `json:"mode"`
	Project     string                `json:"project"`
	Job         interactionHookJobIn  `json:"job"`
	Interaction interactionHookItemIn `json:"interaction"`
}

type interactionHookJobIn struct {
	ID     string   `json:"id"`
	Agent  string   `json:"agent"`
	Runner string   `json:"runner"`
	Title  string   `json:"title,omitempty"`
	Tags   []string `json:"tags"`
}

type interactionHookItemIn struct {
	ID         string               `json:"id"`
	Type       string               `json:"type"`
	Prompt     string               `json:"prompt"`
	PolicyHint string               `json:"policy_hint,omitempty"`
	Options    []InteractionOption  `json:"options"`
	ToolCall   *InteractionToolCall `json:"tool_call,omitempty"`
}

// interactionHookOutcome is the aggregate result of running job.interaction hooks.
type interactionHookOutcome struct {
	answered bool
	answer   string
	by       string
	reason   string
	records  []decisionRecord
}

// isInteractionHookEligible reports whether an interaction may be decided by a
// job.interaction hook. Free-text questions and multi-select choices always go to a human.
func isInteractionHookEligible(it Interaction) bool {
	if it.Multi {
		return false
	}
	switch it.Type {
	case InteractionTypePermission, InteractionTypeChoice, InteractionTypeConfirmation:
		return true
	default:
		return false
	}
}

// canDecideInteraction reports whether it is eligible and at least one enabled
// job.interaction hook applies to snap.
func (s *Service) canDecideInteraction(snap JobResult, it Interaction) bool {
	if !isInteractionHookEligible(it) {
		return false
	}
	cfg := s.config()
	return len(cfg.DecisionHooksFor(config.DecisionPointInteraction, snap.ProjectKey, hiddenJobTag(snap.Tags))) > 0
}

// entryHookContext derives a context cancelled as soon as either entry.done or the
// service's shutdown signal closes. Callers must invoke the returned cancel func to
// avoid leaking the listener goroutine (G051).
func (s *Service) entryHookContext(entry *jobEntry) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	done := entry.done
	closing := s.bg.closingCh()
	go func() {
		select {
		case <-done:
			cancel()
		case <-closing:
			cancel()
		case <-stop:
		}
	}()
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			close(stop)
			cancel()
		})
	}
}

func interactionCandidateOptions(it Interaction) []InteractionOption {
	if len(it.Options) == 0 && it.Type == InteractionTypeConfirmation {
		return []InteractionOption{
			{ID: "yes", Value: "yes", Label: "Yes"},
			{ID: "no", Value: "no", Label: "No"},
		}
	}
	return it.Options
}

func buildInteractionHookItem(it Interaction, rawOpts []InteractionOption) interactionHookItemIn {
	opts := make([]InteractionOption, len(rawOpts))
	for i, o := range rawOpts {
		opts[i] = InteractionOption{
			ID:          o.ID,
			Value:       sanitizeDecisionText(o.Value, decisionPromptMax),
			Label:       sanitizeDecisionText(o.Label, decisionPromptMax),
			Kind:        o.Kind,
			Description: sanitizeDecisionText(o.Description, decisionPromptMax),
		}
	}
	var tc *InteractionToolCall
	if it.ToolCall != nil {
		cp := *it.ToolCall
		cp.RawInputSummary = sanitizeDecisionText(cp.RawInputSummary, decisionPromptMax)
		tc = &cp
	}
	return interactionHookItemIn{
		ID:         it.ID,
		Type:       it.Type,
		Prompt:     sanitizeDecisionText(it.Prompt, decisionPromptMax),
		PolicyHint: sanitizeDecisionText(it.PolicyHint, decisionPromptMax),
		Options:    opts,
		ToolCall:   tc,
	}
}

func findInteractionOption(opts []InteractionOption, want string) (InteractionOption, bool) {
	want = strings.TrimSpace(want)
	for _, opt := range opts {
		if (opt.ID != "" && opt.ID == want) || (opt.Value != "" && opt.Value == want) {
			return opt, true
		}
	}
	return InteractionOption{}, false
}

func canonicalOptionAnswer(opt InteractionOption) string {
	if opt.Value != "" {
		return opt.Value
	}
	return opt.ID
}

func findRejectOption(itType string, opts []InteractionOption) (string, bool) {
	for _, opt := range opts {
		if opt.Kind == "reject_once" {
			return canonicalOptionAnswer(opt), true
		}
	}
	if itType == InteractionTypeConfirmation {
		if opt, ok := findInteractionOption(opts, "no"); ok {
			return canonicalOptionAnswer(opt), true
		}
	}
	return "", false
}

func appendRejectFallbackReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return noRejectFallbackMsg
	}
	return reason + "; " + noRejectFallbackMsg
}

// decideInteraction runs configured job.interaction hooks in order. It must be
// called outside entry.mu.
func (s *Service) decideInteraction(ctx context.Context, snap JobResult, it Interaction) interactionHookOutcome {
	if !isInteractionHookEligible(it) {
		return interactionHookOutcome{}
	}
	cfg := s.config()
	hooks := cfg.DecisionHooksFor(config.DecisionPointInteraction, snap.ProjectKey, hiddenJobTag(snap.Tags))
	if len(hooks) == 0 {
		return interactionHookOutcome{}
	}

	rawOpts := interactionCandidateOptions(it)
	item := buildInteractionHookItem(it, rawOpts)
	jobIn := interactionHookJobIn{
		ID:     snap.ID,
		Agent:  snap.Agent,
		Runner: snap.Runner,
		Title:  snap.Title,
		Tags:   nonNilStrings(snap.Tags),
	}

	var records []decisionRecord
	for _, hook := range hooks {
		if ctx.Err() != nil {
			return interactionHookOutcome{records: records}
		}
		in := interactionHookInput{
			Version:     decisionInputVersion,
			Point:       config.DecisionPointInteraction,
			Hook:        hook.Name,
			Mode:        hook.EffectiveMode(),
			Project:     snap.ProjectKey,
			Job:         jobIn,
			Interaction: item,
		}
		ans, err := runDecisionHook(ctx, cfg, hook, config.DecisionPointInteraction, in)
		if ctx.Err() != nil {
			// Job ended or service is shutting down: do not turn cancellation into on_error: deny.
			return interactionHookOutcome{records: records}
		}

		var canonicalAnswer string
		if err == nil {
			switch ans.Decision {
			case decisionAnswerOpt:
				opt, ok := findInteractionOption(rawOpts, ans.OptionID)
				if !ok {
					err = fmt.Errorf("option_id %q does not match any interaction option", ans.OptionID)
				} else if opt.Kind == "allow_always" && !hook.AllowPersistent {
					err = fmt.Errorf("option_id %q selects persistent allow (allow_always) but allow_persistent is false", ans.OptionID)
				} else {
					canonicalAnswer = canonicalOptionAnswer(opt)
				}
			case decisionReject:
				rejectAnswer, ok := findRejectOption(it.Type, rawOpts)
				if !ok {
					ans.Decision = decisionAsk
					ans.Reason = appendRejectFallbackReason(ans.Reason)
				} else {
					canonicalAnswer = rejectAnswer
				}
			}
		}

		if hook.IsShadow() {
			rec := shadowDecisionRecord(hook, config.DecisionPointInteraction, ans, err, nil)
			slog.Info("decision_hook.shadow", "event", "decision_hook.shadow",
				"name", hook.Name, "point", config.DecisionPointInteraction,
				"project", snap.ProjectKey, "job_id", snap.ID, "interaction_id", it.ID,
				"would_decide", rec.WouldDecide, "option_id", rec.OptionID,
				"reason", rec.Reason, "err", rec.Error)
			records = append(records, rec)
			continue
		}

		if err != nil {
			rec := decisionFailure(hook, config.DecisionPointInteraction, err)
			if rec.Decision == config.DecisionOnErrorDeny {
				rejectAnswer, ok := findRejectOption(it.Type, rawOpts)
				if !ok {
					rec.Decision = decisionAsk
					rec.Reason = appendRejectFallbackReason(rec.Reason)
					slog.Warn("decision_hook.reject_fallback_ask", "event", "decision_hook.reject_fallback_ask",
						"name", hook.Name, "point", config.DecisionPointInteraction,
						"project", snap.ProjectKey, "job_id", snap.ID, "interaction_id", it.ID,
						"reason", rec.Reason)
					records = append(records, rec)
					continue
				}
				rec.OptionID = rejectAnswer
				records = append(records, rec)
				return interactionHookOutcome{
					answered: true,
					answer:   rejectAnswer,
					by:       answeredByHookPrefix + hook.Name,
					reason:   rec.Reason,
					records:  records,
				}
			}
			records = append(records, rec)
			continue
		}

		rec := decisionRecord{
			Point:    config.DecisionPointInteraction,
			Hook:     hook.Name,
			Decision: ans.Decision,
			Reason:   ans.Reason,
		}
		switch ans.Decision {
		case decisionAnswerOpt, decisionReject:
			rec.OptionID = canonicalAnswer
			records = append(records, rec)
			slog.Info("decision_hook.interaction_decided", "event", "decision_hook.interaction_decided",
				"name", hook.Name, "point", config.DecisionPointInteraction,
				"project", snap.ProjectKey, "job_id", snap.ID, "interaction_id", it.ID,
				"decision", ans.Decision, "option_id", canonicalAnswer, "reason", ans.Reason)
			return interactionHookOutcome{
				answered: true,
				answer:   canonicalAnswer,
				by:       answeredByHookPrefix + hook.Name,
				reason:   ans.Reason,
				records:  records,
			}
		default:
			records = append(records, rec)
		}
	}
	return interactionHookOutcome{records: records}
}
