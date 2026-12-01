package config

import (
	"fmt"
	"regexp"
	"strings"
)

// ProjectStage is the per-project setting of the stage flow (plan 2026-11-26-flow-progression-plan.md §0.6):
//
//	projects:
//	  <key>:
//	    stage:
//	      enabled: false              # default true; false stops the start-a-flow prompts
//	      verify_templates: [verify]  # workflow templates whose finished run satisfies the verify gate
//	      verify_cmd: go test ./...   # the check command the built-in verify template must have run
//	      small_self_verify: false    # default true; lets the agent finish a small flow's verify step itself
//
// verify_cmd is optional: when it is empty the code repository's own `.gofer/stage.yaml`
// (`verify_cmd: <script>`, read from the flow's start commit) declares it; this setting wins.
//
// small_self_verify is a server-configuration switch only: the repository's `.gofer/stage.yaml`
// cannot set it, because the agent under check can edit that file.
//
// A flow that was already started is not affected by `enabled`.
type ProjectStage struct {
	// Enabled is a pointer so unset (nil) stays distinguishable from an explicit false.
	Enabled *bool `yaml:"enabled,omitempty"`
	// SmallSelfVerify lets a `small` flow's verify step be satisfied without a person: a
	// finished run of one of the verify templates kept in the project's own repository counts,
	// and the agent may finish the step itself with `gofer stage done --verified "<what it ran,
	// how it went>"`. A pointer so unset (nil = on) stays distinguishable from an explicit
	// false, which puts the small flow back on the strict rule a `feature` flow always has.
	SmallSelfVerify *bool `yaml:"small_self_verify,omitempty"`
	// VerifyTemplates names the workflow templates whose runs count for the verify gate.
	// Empty = DefaultStageVerifyTemplates.
	VerifyTemplates []string `yaml:"verify_templates,omitempty"`
	// VerifyCmd is the check command of the built-in `verify` workflow template (a bash
	// script, the same meaning as the template's `run:`). A run of that template satisfies
	// the verify gate only when it ran exactly this command; `wf run --template verify`
	// without `cmd` uses it. It executes a command, so it is an entry-exec field.
	VerifyCmd string `yaml:"verify_cmd,omitempty"`
}

// DefaultStageVerifyTemplates is the verify gate's template list when a project names none.
var DefaultStageVerifyTemplates = []string{"verify"}

// stageTemplateNameRe is the shape of a workflow template name (the same rule as
// workflow.CheckTemplateName, which the config package cannot import).
var stageTemplateNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// StageEnabled reports whether the project's stage flow is on (default true).
func (p ProjectConfig) StageEnabled() bool {
	return p.Stage == nil || p.Stage.Enabled == nil || *p.Stage.Enabled
}

// StageVerifyTemplates returns the workflow templates the verify gate looks for, as a copy.
func (p ProjectConfig) StageVerifyTemplates() []string {
	if p.Stage != nil && len(p.Stage.VerifyTemplates) > 0 {
		return append([]string(nil), p.Stage.VerifyTemplates...)
	}
	return append([]string(nil), DefaultStageVerifyTemplates...)
}

// StageVerifyCmd returns the project's configured check command, trimmed ("" = not configured).
func (p ProjectConfig) StageVerifyCmd() string {
	if p.Stage == nil {
		return ""
	}
	return strings.TrimSpace(p.Stage.VerifyCmd)
}

// StageSmallSelfVerify reports whether a `small` flow of the project may finish its verify step
// on its own (default true).
func (p ProjectConfig) StageSmallSelfVerify() bool {
	return p.Stage == nil || p.Stage.SmallSelfVerify == nil || *p.Stage.SmallSelfVerify
}

// StageSmallSelfVerifyFor is StageSmallSelfVerify of the named project; an unknown key keeps the
// default (on).
func (c *Config) StageSmallSelfVerifyFor(projectKey string) bool {
	if p, ok := c.Projects[projectKey]; ok {
		return p.StageSmallSelfVerify()
	}
	return true
}

// StageVerifyCmdFor is StageVerifyCmd of the named project ("" for an unknown key).
func (c *Config) StageVerifyCmdFor(projectKey string) string {
	if p, ok := c.Projects[projectKey]; ok {
		return p.StageVerifyCmd()
	}
	return ""
}

// StageEnabledFor is StageEnabled of the named project; an unknown key is enabled (the default).
func (c *Config) StageEnabledFor(projectKey string) bool {
	if p, ok := c.Projects[projectKey]; ok {
		return p.StageEnabled()
	}
	return true
}

// StageVerifyTemplatesFor is StageVerifyTemplates of the named project (the default for an unknown key).
func (c *Config) StageVerifyTemplatesFor(projectKey string) []string {
	if p, ok := c.Projects[projectKey]; ok {
		return p.StageVerifyTemplates()
	}
	return append([]string(nil), DefaultStageVerifyTemplates...)
}

// validate checks the stage block; a nil block is valid.
func (s *ProjectStage) validate() error {
	if s == nil {
		return nil
	}
	seen := map[string]bool{}
	for _, name := range s.VerifyTemplates {
		name = strings.TrimSpace(name)
		if name == "" || name == "." || name == ".." || !stageTemplateNameRe.MatchString(name) {
			return fmt.Errorf("stage.verify_templates: invalid template name %q (allowed characters: A-Z a-z 0-9 . _ -)", name)
		}
		if seen[name] {
			return fmt.Errorf("stage.verify_templates: duplicate template %q", name)
		}
		seen[name] = true
	}
	return nil
}
