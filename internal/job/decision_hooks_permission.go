package job

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/config"
)

// SessionPermissionHookTotalBudget caps the combined wall time of all
// session.permission hooks executed for a single terminal permission request.
// It stays strictly below internal/client's 30s default HTTP timeout.
const SessionPermissionHookTotalBudget = 20 * time.Second

// maxPermissionDenyReasonBytes caps a deny reason carried back as "deny:<reason>".
const maxPermissionDenyReasonBytes = 256

// SessionPermissionHookSuggestion is one offered persistent-allow suggestion
// passed to a session.permission hook with its zero-based index.
type SessionPermissionHookSuggestion struct {
	Index int    `json:"index"`
	Label string `json:"label"`
}

// SessionPermissionHookRequest is the already-sanitised input for
// DecideSessionPermission.
type SessionPermissionHookRequest struct {
	ProjectKey  string
	SessionID   string
	Agent       string
	Cwd         string
	CallerID    string
	ToolName    string
	Summary     string
	Input       string
	Suggestions []SessionPermissionHookSuggestion
}

// SessionPermissionShadowRecord describes one shadow-mode session.permission
// hook evaluation to be written to the session audit log.
type SessionPermissionShadowRecord struct {
	Hook        string `json:"hook"`
	Mode        string `json:"mode"`
	WouldDecide string `json:"would_decide"`
	Reason      string `json:"reason,omitempty"`
	Error       string `json:"error,omitempty"`
	ToolName    string `json:"tool_name"`
}

// Detail converts the shadow record into the audit payload map expected by
// sessionrelay.RecordPermissionHookShadow.
func (r SessionPermissionShadowRecord) Detail() map[string]any {
	d := map[string]any{
		"hook":         r.Hook,
		"mode":         r.Mode,
		"would_decide": r.WouldDecide,
		"tool_name":    r.ToolName,
	}
	if r.Reason != "" {
		d["reason"] = r.Reason
	}
	if r.Error != "" {
		d["error"] = r.Error
	}
	return d
}

// SessionPermissionHookOutcome is the aggregate result of running configured
// session.permission hooks for one request.
type SessionPermissionHookOutcome struct {
	Matched       bool
	Answer        string
	HookName      string
	ShadowRecords []SessionPermissionShadowRecord
}

type sessionPermissionHookInput struct {
	Version    int                                `json:"version"`
	Point      string                             `json:"point"`
	Hook       string                             `json:"hook"`
	Mode       string                             `json:"mode"`
	Project    string                             `json:"project"`
	Session    sessionPermissionHookSessionIn     `json:"session"`
	Permission sessionPermissionHookPermissionIn  `json:"permission"`
}

type sessionPermissionHookSessionIn struct {
	ID       string `json:"id"`
	Agent    string `json:"agent"`
	Cwd      string `json:"cwd,omitempty"`
	CallerID string `json:"caller_id,omitempty"`
}

type sessionPermissionHookPermissionIn struct {
	Kind        string                            `json:"kind"`
	ToolName    string                            `json:"tool_name"`
	Summary     string                            `json:"summary"`
	Input       string                            `json:"input,omitempty"`
	Suggestions []SessionPermissionHookSuggestion `json:"suggestions"`
}

// HasPermissionHooks reports whether at least one enabled session.permission
// hook applies to projectKey. It reads the current (hot-reloadable) config.
func (s *Service) HasPermissionHooks(projectKey string) bool {
	if s == nil {
		return false
	}
	return len(s.config().DecisionHooksFor(config.DecisionPointSessionPermission, projectKey, false)) > 0
}

// DecideSessionPermission runs configured session.permission hooks serially
// under a hard SessionPermissionHookTotalBudget while respecting upstream ctx
// cancellation. It performs output validation and the allow_persistent guardrail
// before branching on mode: shadow.
func (s *Service) DecideSessionPermission(ctx context.Context, req SessionPermissionHookRequest) SessionPermissionHookOutcome {
	if s == nil {
		return SessionPermissionHookOutcome{}
	}
	cfg := s.config()
	hooks := cfg.DecisionHooksFor(config.DecisionPointSessionPermission, req.ProjectKey, false)
	if len(hooks) == 0 {
		return SessionPermissionHookOutcome{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	budgetCtx, cancel := context.WithTimeout(ctx, SessionPermissionHookTotalBudget)
	defer cancel()

	suggestions := make([]SessionPermissionHookSuggestion, len(req.Suggestions))
	for i, sg := range req.Suggestions {
		suggestions[i] = SessionPermissionHookSuggestion{
			Index: sg.Index,
			Label: sanitizeDecisionText(sg.Label, decisionPromptMax),
		}
	}
	toolName := sanitizeDecisionText(req.ToolName, decisionPromptMax)
	permIn := sessionPermissionHookPermissionIn{
		Kind:        "permission",
		ToolName:    toolName,
		Summary:     sanitizeDecisionText(req.Summary, decisionPromptMax),
		Input:       sanitizeDecisionText(req.Input, decisionPromptMax),
		Suggestions: suggestions,
	}
	sessIn := sessionPermissionHookSessionIn{
		ID:       req.SessionID,
		Agent:    req.Agent,
		Cwd:      req.Cwd,
		CallerID: req.CallerID,
	}

	var outcome SessionPermissionHookOutcome
	for _, hook := range hooks {
		if budgetCtx.Err() != nil {
			return outcome
		}
		in := sessionPermissionHookInput{
			Version:    decisionInputVersion,
			Point:      config.DecisionPointSessionPermission,
			Hook:       hook.Name,
			Mode:       hook.EffectiveMode(),
			Project:    req.ProjectKey,
			Session:    sessIn,
			Permission: permIn,
		}
		ans, err := runDecisionHook(budgetCtx, cfg, hook, config.DecisionPointSessionPermission, in)
		if budgetCtx.Err() != nil && ctx.Err() != nil {
			// Upstream caller cancelled (e.g. Esc / disconnect): stop immediately.
			return outcome
		}

		var mappedAnswer string
		if err == nil {
			switch ans.Decision {
			case decisionAllow:
				if ans.SuggestionIndex != nil {
					idx := *ans.SuggestionIndex
					if idx < 0 || idx >= len(req.Suggestions) {
						err = fmt.Errorf("suggestion_index %d out of range [0, %d)", idx, len(req.Suggestions))
					} else if !hook.AllowPersistent {
						err = fmt.Errorf("suggestion_index %d selects persistent allow but allow_persistent is false", idx)
					} else {
						mappedAnswer = fmt.Sprintf("always:%d", idx)
					}
				} else {
					mappedAnswer = decisionAllow
				}
			case decisionDeny:
				reason := strings.TrimSpace(sanitizeDecisionText(strings.TrimSpace(ans.Reason), maxPermissionDenyReasonBytes))
				if reason != "" {
					mappedAnswer = "deny:" + reason
				} else {
					mappedAnswer = decisionDeny
				}
			}
		}

		if hook.IsShadow() {
			rec := shadowDecisionRecord(hook, config.DecisionPointSessionPermission, ans, err, nil)
			sr := SessionPermissionShadowRecord{
				Hook:        hook.Name,
				Mode:        config.DecisionModeShadow,
				WouldDecide: rec.WouldDecide,
				Reason:      strings.TrimSpace(sanitizeDecisionText(strings.TrimSpace(rec.Reason), maxPermissionDenyReasonBytes)),
				Error:       rec.Error,
				ToolName:    toolName,
			}
			slog.Info("decision_hook.shadow", "event", "decision_hook.shadow",
				"name", hook.Name, "point", config.DecisionPointSessionPermission,
				"project", req.ProjectKey, "session_id", req.SessionID, "tool_name", toolName,
				"would_decide", sr.WouldDecide, "reason", sr.Reason, "err", sr.Error)
			outcome.ShadowRecords = append(outcome.ShadowRecords, sr)
			continue
		}

		if err != nil {
			rec := decisionFailure(hook, config.DecisionPointSessionPermission, err)
			if rec.Decision == config.DecisionOnErrorDeny {
				return SessionPermissionHookOutcome{
					Matched:       true,
					Answer:        decisionDeny,
					HookName:      hook.Name,
					ShadowRecords: outcome.ShadowRecords,
				}
			}
			continue
		}

		switch ans.Decision {
		case decisionAllow, decisionDeny:
			logReason := strings.TrimSpace(sanitizeDecisionText(strings.TrimSpace(ans.Reason), maxPermissionDenyReasonBytes))
			slog.Info("decision_hook.session_permission_decided", "event", "decision_hook.session_permission_decided",
				"name", hook.Name, "point", config.DecisionPointSessionPermission,
				"project", req.ProjectKey, "session_id", req.SessionID, "tool_name", toolName,
				"decision", ans.Decision, "answer", mappedAnswer, "reason", logReason)
			return SessionPermissionHookOutcome{
				Matched:       true,
				Answer:        mappedAnswer,
				HookName:      hook.Name,
				ShadowRecords: outcome.ShadowRecords,
			}
		}
	}
	return outcome
}
