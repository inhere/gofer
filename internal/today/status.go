package today

import (
	"time"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/util"
	"github.com/inhere/gofer/internal/work"
)

// Status is the bottom status bar (design §1.4): runner, today's usage, the steward and
// the version, plus the alerts that turn an item red and move it first.
//
// UsageToday and StewardToday are pointers so they can be LEFT OUT (gofer-7798 第二期): a
// caller under a ceiling gets no server-global numbers (计划决策 2, the console hides those
// blocks). Both are filled for every unrestricted caller, so its payload is unchanged.
type Status struct {
	UsageToday   *UsageToday   `json:"usage_today,omitempty"`
	StewardToday *StewardToday `json:"steward_today,omitempty"`
	Runners      Runners       `json:"runners"`
	Version      string        `json:"version"`
	Alerts       []string      `json:"alerts"`
}

// UsageToday sums today's job usage (by start time, server-local day) and today's
// terminal-session usage (OBS-14, tallied per UTC day).
type UsageToday struct {
	Jobs          int     `json:"jobs"`
	TotalTokens   int64   `json:"total_tokens"`
	CostUSD       float64 `json:"cost_usd"`
	SessionTokens int64   `json:"session_tokens"`
}

// StewardToday is the steward's day: whether it runs, its state, the notes it wrote and
// the auto tidy-ups done today, and today's review state.
type StewardToday struct {
	Enabled   bool   `json:"enabled"`
	State     string `json:"state,omitempty"`
	Notes     int    `json:"notes"`
	Summaries int    `json:"summaries"`
	// Advice counts the cards the steward advised today (T4; a person's advice is not counted).
	Advice int    `json:"advice"`
	Review string `json:"review,omitempty"`
}

// Runners is the runner part of the status bar plus the jobs running now.
type Runners struct {
	RunnerStatus
	RunningJobs int `json:"running_jobs"`
}

// digest renders the one-line digest. A query that carries the caller's项目范围 (gofer-7798
// 第二期) gets the 「自上次打开」 counts summed over its own projects and the work digest built
// from its own work items only; the unchanged query (nil restriction) is the historical path.
func (s *Service) digest(lang i18n.Lang, now time.Time, q Query) (Digest, error) {
	since := q.Since
	if since <= 0 {
		since = startOfDay(now).Unix()
	}
	// today.digest_slow: one WARN naming which part of the digest was slow.
	timer := util.NewPhaseTimer()
	defer timer.Report("today.digest_slow")
	var counts jobstore.JobOutcomeCounts
	var err error
	if q.Projects != nil {
		counts, err = s.d.Store.JobOutcomesSinceProjects(since, q.Projects)
	} else {
		counts, err = s.d.Store.JobOutcomesSince(since)
	}
	timer.Mark("job_outcomes")
	if err != nil {
		return Digest{}, err
	}
	d := Digest{SinceLast: SinceLast{Since: since, JobsDone: counts.Done, JobsFailed: counts.Failed, Commits: counts.Commits}}
	if s.d.Work != nil {
		// BuildDigestScoped(nil) is BuildDigest: an unrestricted caller reads exactly what it did.
		wd, err := s.d.Work.BuildDigestScopedIn(lang, now, q.ProjectAllowed)
		timer.Mark("work_digest")
		if err != nil {
			return Digest{}, err
		}
		d.Title, d.Text = wd.Title, wd.Text
	}
	return d, nil
}

func (s *Service) status(lang i18n.Lang, now time.Time) (Status, error) {
	st := Status{Alerts: []string{}, UsageToday: &UsageToday{}, StewardToday: &StewardToday{}}
	midnight := startOfDay(now)
	usage, err := s.d.Store.UsageStats(now.Unix(), []time.Duration{now.Sub(midnight) + time.Second}, 200*time.Millisecond)
	if err != nil {
		return Status{}, err
	}
	for _, w := range usage.Windows {
		st.UsageToday.Jobs, st.UsageToday.TotalTokens, st.UsageToday.CostUSD = w.Total.Jobs, w.Total.TotalTokens, w.Total.CostUSD
	}
	sess, err := s.d.Store.SessionUsageStats(now.Unix(), []time.Duration{0})
	if err != nil {
		return Status{}, err
	}
	for _, w := range sess.Windows {
		st.UsageToday.SessionTokens = w.Total.TotalTokens
	}

	if s.d.Steward != nil {
		ss := s.d.Steward.Status()
		st.StewardToday.Enabled, st.StewardToday.State = ss.Enabled, ss.State
		if ss.LastReview != nil && ss.LastReview.Day == now.Format("2006-01-02") {
			st.StewardToday.Review = ss.LastReview.State
			if ss.LastReview.State == jobstore.StewardReviewFailed {
				st.Alerts = append(st.Alerts, i18n.T(lang, "today.status.review_failed"))
			}
		}
		if ss.AgentError != "" && ss.Enabled {
			st.Alerts = append(st.Alerts, i18n.T(lang, "today.status.agent_unavailable"))
		}
	}
	journal, err := s.d.Store.ListRecentWorkJournal(midnight.Unix(), 2000)
	if err != nil {
		return Status{}, err
	}
	for _, e := range journal {
		if e.Kind == jobstore.WorkJournalSteward {
			st.StewardToday.Notes++
		}
	}
	if st.StewardToday.Summaries, err = s.d.Store.CountAutoWorkSummaries(midnight.Unix()); err != nil {
		return Status{}, err
	}
	if st.StewardToday.Advice, err = s.d.Store.CountAuditTargetsSince(jobstore.TodayAdviceAudit, work.ActorSteward, midnight.Unix()); err != nil {
		return Status{}, err
	}

	if s.d.Runners != nil {
		st.Runners.RunnerStatus = s.d.Runners()
		for _, name := range st.Runners.Offline {
			st.Alerts = append([]string{i18n.T(lang, "today.status.runner_offline", "name", name)}, st.Alerts...)
		}
	}
	byStatus, err := s.d.Store.CountJobsByStatus()
	if err != nil {
		return Status{}, err
	}
	st.Runners.RunningJobs = byStatus[job.StatusRunning]
	if s.d.Version != nil {
		st.Version = s.d.Version()
	}
	return st, nil
}

// running counts the terminal sessions in the running state and the jobs running now, within the
// caller's projects when the query carries a restriction (the same predicate / literal list the
// cards and the digest use).
func (s *Service) running(q Query) (Running, error) {
	var r Running
	sessions, err := s.d.Store.ListAgentSessions(jobstore.ListSessionsOpts{State: jobstore.SessionRunning, Limit: 5000})
	if err != nil {
		return Running{}, err
	}
	for _, a := range sessions {
		if q.ProjectAllowed == nil || q.ProjectAllowed(a.ProjectKey) {
			r.Sessions++
		}
	}
	var byStatus map[string]int
	if q.Projects != nil {
		byStatus, err = s.d.Store.CountJobsByStatusProjects(q.Projects)
	} else {
		byStatus, err = s.d.Store.CountJobsByStatus()
	}
	if err != nil {
		return Running{}, err
	}
	r.Jobs = byStatus[job.StatusRunning]
	return r, nil
}
