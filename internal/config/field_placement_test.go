package config

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// reflectYAMLPaths lists every yaml key path under t (map and slice elements are spelled
// `*`), at every depth. It is the ground truth the guard tests compare the tables with.
func reflectYAMLPaths(t reflect.Type, prefix string, seen map[reflect.Type]bool, out map[string]bool) {
	for t.Kind() == reflect.Ptr || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	defer delete(seen, t)
	for i := range t.NumField() {
		f := t.Field(i)
		if f.PkgPath != "" {
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "-" {
			continue
		}
		if strings.Contains(opts, "inline") {
			reflectYAMLPaths(f.Type, prefix, seen, out)
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		p := name
		if prefix != "" {
			p = prefix + "." + name
		}
		out[p] = true
		ct := f.Type
		for ct.Kind() == reflect.Ptr {
			ct = ct.Elem()
		}
		if ct.Kind() == reflect.Map || ct.Kind() == reflect.Slice {
			reflectYAMLPaths(ct.Elem(), p+".*", seen, out)
			continue
		}
		reflectYAMLPaths(ct, p, seen, out)
	}
}

func allConfigPaths() map[string]bool {
	out := map[string]bool{}
	reflectYAMLPaths(reflect.TypeOf(Config{}), "", map[reflect.Type]bool{}, out)
	return out
}

// requiredPlacementPaths is the granularity the table must cover: every top-level key,
// every `server.*` field, and every field of the entry-keyed sections.
func requiredPlacementPaths(all map[string]bool) []string {
	var req []string
	for p := range all {
		parts := strings.Split(p, ".")
		switch {
		case len(parts) == 1:
			req = append(req, p)
		case parts[0] == "server" && len(parts) == 2:
			req = append(req, p)
		case slices.Contains([]string{"agents", "projects", "runners", "roles"}, parts[0]) && len(parts) == 3 && parts[1] == "*":
			req = append(req, p)
		}
	}
	slices.Sort(req)
	return req
}

// TestEveryConfigKeyHasPlacement: a new yaml field with no row fails. Register it in
// internal/config/field_placement.go (fieldPlacements) with its owner, timing, secret
// flag and exception — and, if its name looks sensitive, in sensitiveKeyAssessments below.
func TestEveryConfigKeyHasPlacement(t *testing.T) {
	all := allConfigPaths()
	for _, p := range requiredPlacementPaths(all) {
		if _, ok := fieldPlacements[p]; !ok {
			t.Errorf("config key %q has no row in fieldPlacements: classify it in internal/config/field_placement.go (owner / timing / secret / exception)", p)
		}
	}
	// And the other direction: a row for a key that no longer exists is a typo or stale.
	for _, p := range FieldPlacementPaths() {
		if !all[p] {
			t.Errorf("fieldPlacements row %q matches no yaml key of Config: remove or fix it in internal/config/field_placement.go", p)
		}
	}
}

func TestFieldPlacementRowsAreWellFormed(t *testing.T) {
	owners := []Owner{OwnerFileBoot, OwnerFileSecret, OwnerFileHost, OwnerFileRootAdmin, OwnerUsersTable, OwnerDBHot, OwnerDBRestart, OwnerDBExec}
	for _, p := range FieldPlacementPaths() {
		fp := fieldPlacements[p]
		if !slices.Contains(owners, fp.Owner) {
			t.Errorf("%s: owner %q", p, fp.Owner)
		}
		if fp.Timing != TimingHot && fp.Timing != TimingRestart {
			t.Errorf("%s: timing %q", p, fp.Timing)
		}
		if !slices.Contains([]FieldException{ExceptionNone, ExceptionFileOnly, ExceptionEntryExec}, fp.Exception) {
			t.Errorf("%s: exception %q", p, fp.Exception)
		}
		// db-restart rows must say restart; hot owners must say hot unless the row is
		// an explicit restart override.
		if fp.Owner == OwnerDBRestart && fp.Timing != TimingRestart {
			t.Errorf("%s: db-restart owner with timing %s", p, fp.Timing)
		}
	}
}

// The five columns for a few rows whose meaning the design spells out.
func TestFieldMetaForKnownRows(t *testing.T) {
	cases := []struct {
		path string
		want FieldMeta
	}{
		{"server.addr", FieldMeta{Path: "server.addr", FieldPlacement: FieldPlacement{OwnerFileBoot, TimingRestart, false, ExceptionNone}, Writable: false}},
		{"server.max_job_timeout_sec", FieldMeta{Path: "server.max_job_timeout_sec", FieldPlacement: FieldPlacement{OwnerDBHot, TimingHot, false, ExceptionNone}, Writable: true}},
		{"server.metrics.token", FieldMeta{Path: "server.metrics.token", FieldPlacement: FieldPlacement{OwnerFileSecret, TimingRestart, true, ExceptionFileOnly}, Writable: false}},
		{"agents.claude.command", FieldMeta{Path: "agents.*.command", FieldPlacement: FieldPlacement{OwnerDBHot, TimingHot, false, ExceptionNone}, Writable: true}},
		{"agents.claude.env", FieldMeta{Path: "agents.*.env", FieldPlacement: FieldPlacement{OwnerDBHot, TimingHot, true, ExceptionNone}, Writable: true}},
		{"agents.claude.acp.modes", FieldMeta{Path: "agents.*.acp", FieldPlacement: FieldPlacement{OwnerDBHot, TimingHot, false, ExceptionNone}, Writable: true}},
		{"projects.p.verify", FieldMeta{Path: "projects.*.verify", FieldPlacement: FieldPlacement{OwnerDBHot, TimingHot, false, ExceptionEntryExec}, Writable: false}},
		{"projects.p.stage.verify_cmd", FieldMeta{Path: "projects.*.stage.verify_cmd", FieldPlacement: FieldPlacement{OwnerDBHot, TimingHot, false, ExceptionEntryExec}, Writable: false}},
		{"projects.p.stage.enabled", FieldMeta{Path: "projects.*.stage", FieldPlacement: FieldPlacement{OwnerDBHot, TimingHot, false, ExceptionNone}, Writable: false}},
		{"projects.p.secrets", FieldMeta{Path: "projects.*.secrets", FieldPlacement: FieldPlacement{OwnerFileSecret, TimingHot, false, ExceptionFileOnly}, Writable: false}},
		{"server.callers.ci.ceiling", FieldMeta{Path: "server.callers.*.ceiling", FieldPlacement: FieldPlacement{OwnerUsersTable, TimingHot, false, ExceptionNone}, Writable: false}},
		{"server.event_hooks", FieldMeta{Path: "server.event_hooks", FieldPlacement: FieldPlacement{OwnerDBExec, TimingHot, false, ExceptionNone}, Writable: false}},
		{"server.governance", FieldMeta{Path: "server.governance", FieldPlacement: FieldPlacement{OwnerDBRestart, TimingRestart, false, ExceptionNone}, Writable: false}},
		{"runners.peer.base_url", FieldMeta{Path: "runners.*.base_url", FieldPlacement: FieldPlacement{OwnerDBExec, TimingRestart, false, ExceptionNone}, Writable: false}},
	}
	for _, tc := range cases {
		got, ok := FieldMetaFor(tc.path)
		if !ok {
			t.Errorf("%s: miss", tc.path)
			continue
		}
		if got != tc.want {
			t.Errorf("%s:\n got  %v\n want %v", tc.path, got, tc.want)
		}
	}
	if _, ok := FieldMetaFor("no_such_section.x"); ok {
		t.Error("an unknown path must be a miss, not a default row")
	}
}

// Writable is carried over from fieldPolicies unchanged. These rows are writable by the
// current plain write path although the table marks an exception: later tasks must start
// refusing them (T4 file-only, T12 entry-exec). Pinning the list means the divergence
// cannot grow or vanish unnoticed.
func TestPlacementWritableDivergesFromExceptionOnlyForKnownRows(t *testing.T) {
	var got []string
	for _, p := range FieldPlacementPaths() {
		m, _ := FieldMetaFor(p)
		if m.Writable && m.Exception != ExceptionNone {
			got = append(got, p)
		}
	}
	want := []string{"server.runner_probe.interval_seconds", "session.inject_commands"}
	if !slices.Equal(got, want) {
		t.Errorf("writable rows with an exception = %v, want %v", got, want)
	}
}

// Every project field that executes commands or grants the ability to is entry-exec.
func TestExecClassProjectFields(t *testing.T) {
	got := EntryExecFields("projects.")
	want := []string{"projects.*.allow_exec", "projects.*.delivery", "projects.*.job_env_allow", "projects.*.stage.verify_cmd", "projects.*.verify"}
	if !slices.Equal(got, want) {
		t.Errorf("entry-exec project fields = %v, want %v", got, want)
	}
}

// --- guard B: sensitive key names need an explicit assessment --------------------------

var sensitiveKeyRe = regexp.MustCompile(`(?i)command|exec|secret|token|url|hook|env|verify`)

type verdict string

const (
	// verdictExec: high risk; the placement must make it db-exec or entry-exec.
	verdictExec verdict = "exec"
	// verdictFile: stays in the file; the placement must be a file-* owner or file-only.
	verdictFile verdict = "file"
	// verdictOrdinary: evaluated and plain; the reason says why.
	verdictOrdinary verdict = "ordinary"
)

type assessment struct {
	verdict verdict
	reason  string
}

// sensitiveKeyAssessments is the explicit evaluation table. The regexp above only forces
// a row to exist; the verdict and its reason are a human's. Adding a field whose name
// matches the pattern fails TestSensitiveKeysAreAssessed until a row is added here.
var sensitiveKeyAssessments = map[string]assessment{
	// server
	"server.token":                                  {verdictFile, "boot credential, read before the database opens"},
	"server.token_env":                              {verdictFile, "boot: names the variable holding server.token"},
	"server.allow_empty_token":                      {verdictFile, "boot flag that decides whether an unauthenticated server may start"},
	"server.metrics.token":                          {verdictFile, "metrics scrape credential; read only from the file by exception"},
	"server.callers.*.token":                        {verdictOrdinary, "database users keep only a sha256 hash; root administrators keep theirs in the file (can_admin rule)"},
	"server.callers.*.token_env":                    {verdictFile, "names a variable of the server process; only file entries can use it"},
	"server.callers.*.ceiling.allow_exec":           {verdictOrdinary, "a cap on the caller, not a command; /v1/callers* is root-only"},
	"server.workers.*.token":                        {verdictOrdinary, "credential, masked in views; a stored entry holds token_hash instead"},
	"server.workers.*.token_hash":                   {verdictOrdinary, "sha256 of the token, masked in views and audit; not a credential"},
	"server.workers.*.token_env":                    {verdictOrdinary, "variable name only"},
	"server.notification.webhooks":                  {verdictOrdinary, "already editable through the console write endpoint"},
	"server.notification.webhooks.*.url":            {verdictOrdinary, "already editable; secret flag masks it in views"},
	"server.notification.webhooks.*.secret_env":     {verdictOrdinary, "variable name only"},
	"server.inbox.rules.*.include_exec":             {verdictOrdinary, "inbox filter switch; nothing is executed"},
	"server.event_hooks":                            {verdictExec, "runs commands on the server host"},
	"server.event_hooks.*.command":                  {verdictExec, "argv run on the server host"},
	"server.event_hooks.*.env":                      {verdictExec, "environment of a server-side command; values may be secrets"},
	"server.decision_hooks":                         {verdictExec, "runs commands on the server host"},
	"server.decision_hooks.*.command":               {verdictExec, "argv run on the server host"},
	"server.decision_hooks.*.env":                   {verdictExec, "environment of a server-side command; values may be secrets"},
	"server.triggers.*.auth.secret_env":             {verdictExec, "part of the triggers entry, which can keep submitting jobs"},
	"server.triggers.*.auth.verification_token_env": {verdictExec, "part of the triggers entry, which can keep submitting jobs"},
	"server.triggers.*.im.command_prefix":           {verdictOrdinary, "chat text prefix, not an executed command; the surrounding triggers entry is db-exec"},
	"server.update.latest_url":                      {verdictExec, "update source the server fetches from"},
	"server.update.url_template":                    {verdictExec, "update source the server fetches from"},
	"server.web_base_url":                           {verdictOrdinary, "base of links in notifications; no execution"},
	"guest.base_url":                                {verdictOrdinary, "base of guest invite links; no execution, no secret"},
	"server.session_messaging.messenger_command":    {verdictExec, "starts a process on the server"},
	"server.attachments.hourly_per_caller":          {verdictOrdinary, "counter (name contains 'url' by accident)"},
	"server.job_env_denylist":                       {verdictOrdinary, "already editable; only adds to the built-in deny list"},
	"server.background_agents.daily_tokens":         {verdictOrdinary, "a number of tokens, not a credential"},
	// storage / secrets / proxy / mcp
	"storage.cast.encryption.key_env": {verdictFile, "names the variable holding the recording key; storage is boot configuration"},
	"secrets":                         {verdictFile, "registry of where a secret is read; resolved by the executing process"},
	"secrets.*.env":                   {verdictFile, "variable of the executing process"},
	"http_proxy.proxy_url":            {verdictExec, "where all server outbound traffic goes; may embed credentials"},
	"mcp_servers.*.command":           {verdictExec, "argv started on the agent host"},
	"mcp_servers.*.env":               {verdictExec, "environment of an MCP server process; values may be secrets"},
	"mcp_servers.*.url":               {verdictExec, "remote MCP endpoint a job connects to"},
	"mcp_servers.*.secret_env":        {verdictExec, "credential reference of an MCP server entry"},
	"mcp_servers.*.secret_headers":    {verdictExec, "credential-bearing headers of an MCP server entry"},
	// projects
	"projects.*.secrets":                 {verdictFile, "which secrets a project's jobs may ask for; file-only by exception"},
	"projects.*.delivery.token_env":      {verdictExec, "delivery pushes with a server-held credential"},
	"projects.*.allow_exec":              {verdictExec, "grants the ability to run exec jobs"},
	"projects.*.job_env_allow":           {verdictExec, "decides which server variables reach a job"},
	"projects.*.budget.max_tokens":       {verdictOrdinary, "a number of tokens"},
	"projects.*.budget.agent_tokens":     {verdictOrdinary, "a number of tokens"},
	"projects.*.verify":                  {verdictExec, "argv run on the server / worker after a job"},
	"projects.*.verify_timeout_sec":      {verdictOrdinary, "a timeout number; cannot change what runs"},
	"projects.*.stage.verify_cmd":        {verdictExec, "check command the built-in verify template runs on the server / worker"},
	"projects.*.stage.verify_templates":  {verdictOrdinary, "names of workflow templates, not commands"},
	"projects.*.stage.small_self_verify": {verdictOrdinary, "a switch, not a command: it only decides whether an agent may finish a small flow's verify step itself"},
	// agents
	"agents.*.command":                   {verdictOrdinary, "already editable through the write endpoint; moving to the database does not widen exposure"},
	"agents.*.env":                       {verdictOrdinary, "masked in views; the command it feeds is already editable"},
	"agents.*.detect.command":            {verdictExec, "probe run on the host at detect time; file-only today"},
	"agents.*.agent_budget.tokens_args":  {verdictOrdinary, "argv fragment of an agent whose command is already editable"},
	"agents.*.agent_budget.tokens_env":   {verdictOrdinary, "variable name only"},
	"agents.*.agent_budget.cost_env":     {verdictOrdinary, "variable name only"},
	"agents.*.deliver_command":           {verdictOrdinary, "already editable through the write endpoint"},
	"agents.*.acp.mcp_servers.*.command": {verdictOrdinary, "inside the acp block, which is already editable as a whole"},
	"agents.*.acp.mcp_servers.*.env":     {verdictOrdinary, "inside the acp block, which is already editable as a whole"},
	"agents.*.acp.claude_settings_env":   {verdictOrdinary, "inside the acp block, which is already editable as a whole"},
	"agents.*.budget.max_tokens":         {verdictOrdinary, "a number of tokens"},
	"agents.*.budget.agent_tokens":       {verdictOrdinary, "a number of tokens"},
	// runners / roles / session
	"runners.*.base_url":      {verdictExec, "peer-http runner endpoint"},
	"runners.*.token_env":     {verdictExec, "peer-http runner credential reference"},
	"roles.*.env":             {verdictOrdinary, "env preset merged into a job at submit; per-job values win; masked in views"},
	"session.inject_commands": {verdictExec, "commands the server injects into a session"},
}

// TestSensitiveKeysAreAssessed: every key whose NAME matches command|exec|secret|token|
// url|hook|env|verify needs a row in sensitiveKeyAssessments, and the verdict must agree
// with the placement table. The classification is table-driven; the regexp only forces
// the question.
func TestSensitiveKeysAreAssessed(t *testing.T) {
	all := allConfigPaths()
	for p := range all {
		last := p[strings.LastIndex(p, ".")+1:]
		if !sensitiveKeyRe.MatchString(last) {
			continue
		}
		a, ok := sensitiveKeyAssessments[p]
		if !ok {
			t.Errorf("config key %q looks sensitive (name matches command|exec|secret|token|url|hook|env|verify) but has no row in sensitiveKeyAssessments (internal/config/field_placement_test.go): add one with verdict exec / file / ordinary and a one-line reason", p)
			continue
		}
		if a.reason == "" {
			t.Errorf("%s: assessment without a reason", p)
		}
		fp, row, found := FieldPlacementFor(p)
		if !found {
			continue // reported by TestEveryConfigKeyHasPlacement
		}
		switch a.verdict {
		case verdictExec:
			if fp.Owner != OwnerDBExec && fp.Exception != ExceptionEntryExec {
				t.Errorf("%s is assessed exec but its placement row %q is %s/%s: make it db-exec or entry-exec", p, row, fp.Owner, fp.Exception)
			}
		case verdictFile:
			isFile := strings.HasPrefix(string(fp.Owner), "file-") || fp.Exception == ExceptionFileOnly
			if !isFile {
				t.Errorf("%s is assessed file but its placement row %q is %s/%s: keep it in the file", p, row, fp.Owner, fp.Exception)
			}
		case verdictOrdinary:
		default:
			t.Errorf("%s: unknown verdict %q", p, a.verdict)
		}
	}
	// Stale rows: an assessment for a key that is gone (or no longer sensitive-named).
	for p := range sensitiveKeyAssessments {
		if !all[p] {
			t.Errorf("sensitiveKeyAssessments row %q matches no yaml key of Config", p)
		}
	}
}
