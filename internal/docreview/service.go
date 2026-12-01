package docreview

import (
	"errors"
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
)

// ErrUnknownProject is returned when the project key is not registered.
var ErrUnknownProject = errors.New("unknown project")

// ErrNoRound is returned by the round-based diff when the flow has no such review round.
var ErrNoRound = errors.New("review round not found")

// ErrNoDocInRound is returned when a review round did not record the document.
var ErrNoDocInRound = errors.New("the review round did not record this document")

// Deps is what the service needs from the process.
type Deps struct {
	Store *jobstore.Store
	// Config returns the current server configuration; it is called per request.
	Config func() *config.Config
	// Project resolves a project key (the registry's Get).
	Project func(key string) (config.ProjectConfig, error)
}

// Service stores and serves review annotations and the document diffs between review rounds.
type Service struct {
	store   *jobstore.Store
	cfg     func() *config.Config
	project func(key string) (config.ProjectConfig, error)
}

// New builds the service.
func New(d Deps) *Service {
	return &Service{store: d.Store, cfg: d.Config, project: d.Project}
}

// Annotation is a stored annotation with where its quote sits in the current document text.
type Annotation struct {
	jobstore.DocAnnotation
	Located *Located `json:"located,omitempty"`
}

// CreateInput is a new annotation. Path is as the doc reader takes it (Base, when set, is
// the reader's base): the stored path is the resolved project-root-relative one.
type CreateInput struct {
	Project, Base, Path     string
	Quote, Prefix, Suffix   string
	Kind, Body, Replacement string
	WorkItemID, Author      string
}

func (s *Service) proj(key string) (config.ProjectConfig, *config.Config, error) {
	p, err := s.project(key)
	if err != nil {
		return config.ProjectConfig{}, nil, fmt.Errorf("%w: %v", ErrUnknownProject, err)
	}
	return p, s.cfg(), nil
}

// Create stores an annotation on a document. The document must be readable by the doc
// reader and still contain the quote. In a work item's context (WorkItemID set) the item
// must belong to the project, and the annotation joins the flow's newest review round.
func (s *Service) Create(in CreateInput) (Annotation, error) {
	p, cfg, err := s.proj(in.Project)
	if err != nil {
		return Annotation{}, err
	}
	dc, err := project.ReadDoc(cfg, p, in.Base, in.Path)
	if err != nil {
		return Annotation{}, err
	}
	a := jobstore.DocAnnotation{
		Project: in.Project, Path: dc.Path, Quote: in.Quote, Prefix: in.Prefix, Suffix: in.Suffix,
		Kind: in.Kind, Body: in.Body, Replacement: in.Replacement, Author: in.Author,
	}
	if !Locate(dc.Content, a).Found {
		return Annotation{}, fmt.Errorf("%w: the quoted text is not in the document", jobstore.ErrAnnotationInvalid)
	}
	dir, _ := project.RepoOfDoc(cfg.ExecPath(p), dc.Path)
	if out, err := project.GitRO(dir, 1024, "rev-parse", "HEAD"); err == nil {
		a.DocCommit = strings.TrimSpace(out)
	}
	if id := strings.TrimSpace(in.WorkItemID); id != "" {
		item, ok, err := s.store.GetWorkItem(id)
		if err != nil {
			return Annotation{}, err
		}
		if !ok {
			return Annotation{}, jobstore.ErrWorkItemNotFound
		}
		if item.ProjectKey != in.Project {
			return Annotation{}, fmt.Errorf("%w: work item %s belongs to project %q, not %q", jobstore.ErrAnnotationInvalid, id, item.ProjectKey, in.Project)
		}
		a.WorkItemID = id
		if r, found, err := s.store.LatestReviewRound(id); err != nil {
			return Annotation{}, err
		} else if found {
			a.ReviewRound = r.Round
		}
	}
	saved, err := s.store.CreateDocAnnotation(a)
	if err != nil {
		return Annotation{}, err
	}
	return Annotation{DocAnnotation: saved, Located: &Located{Found: true, Line: Locate(dc.Content, saved).Line}}, nil
}

// withLocation fills Located of each annotation from the current text of its document
// (read once per path); a document that cannot be read leaves every annotation of it
// not found.
func (s *Service) withLocation(list []jobstore.DocAnnotation) []Annotation {
	out := make([]Annotation, 0, len(list))
	texts := map[string]*string{}
	for _, a := range list {
		key := a.Project + "\x00" + a.Path
		t, ok := texts[key]
		if !ok {
			t = s.docText(a.Project, a.Path)
			texts[key] = t
		}
		item := Annotation{DocAnnotation: a, Located: &Located{}}
		if t != nil {
			l := Locate(*t, a)
			item.Located = &l
		}
		out = append(out, item)
	}
	return out
}

// docText is the current text of a document by its stored project-root-relative path; nil
// when it cannot be read.
func (s *Service) docText(projectKey, path string) *string {
	p, cfg, err := s.proj(projectKey)
	if err != nil {
		return nil
	}
	dc, err := project.ReadDoc(cfg, p, "", path)
	if err != nil {
		return nil
	}
	return &dc.Content
}

// ListDoc lists the annotations of a project: of one document when path is set (resolved
// like the doc reader), narrowed by state, work item and round (round < 0 = any).
func (s *Service) ListDoc(projectKey, base, path, state, workItem string, round int) ([]Annotation, error) {
	p, cfg, err := s.proj(projectKey)
	if err != nil {
		return nil, err
	}
	f := jobstore.AnnotationFilter{Project: projectKey, State: state, WorkItemID: workItem, Round: round}
	if strings.TrimSpace(path) != "" {
		dc, err := project.ReadDoc(cfg, p, base, path)
		if err != nil {
			return nil, err
		}
		f.Path = dc.Path
	}
	list, err := s.store.ListDocAnnotations(f)
	if err != nil {
		return nil, err
	}
	return s.withLocation(list), nil
}

// ListItem lists the annotations of a work item in a review round (round < 0 = the newest
// round; 0 = those made before any round was recorded), optionally only one state.
func (s *Service) ListItem(id string, round int, state string) (int, []Annotation, error) {
	id = strings.TrimSpace(id)
	if _, ok, err := s.store.GetWorkItem(id); err != nil {
		return 0, nil, err
	} else if !ok {
		return 0, nil, jobstore.ErrWorkItemNotFound
	}
	if round < 0 {
		r, found, err := s.store.LatestReviewRound(id)
		if err != nil {
			return 0, nil, err
		}
		round = 0
		if found {
			round = r.Round
		}
	}
	list, err := s.store.ListDocAnnotations(jobstore.AnnotationFilter{WorkItemID: id, Round: round, State: state})
	if err != nil {
		return 0, nil, err
	}
	return round, s.withLocation(list), nil
}

// owned reads an annotation and checks it belongs to the project.
func (s *Service) owned(projectKey, id string) (jobstore.DocAnnotation, error) {
	a, ok, err := s.store.GetDocAnnotation(id)
	if err != nil {
		return jobstore.DocAnnotation{}, err
	}
	if !ok || a.Project != projectKey {
		return jobstore.DocAnnotation{}, jobstore.ErrAnnotationNotFound
	}
	return a, nil
}

// SetState resolves (state "resolved") or reopens (state "open") an annotation of the project.
func (s *Service) SetState(projectKey, id, state, by string) (Annotation, error) {
	if _, err := s.owned(projectKey, id); err != nil {
		return Annotation{}, err
	}
	a, err := s.store.SetDocAnnotationState(id, state, by)
	if err != nil {
		return Annotation{}, err
	}
	return s.withLocation([]jobstore.DocAnnotation{a})[0], nil
}

// Delete removes an annotation of the project.
func (s *Service) Delete(projectKey, id string) error {
	if _, err := s.owned(projectKey, id); err != nil {
		return err
	}
	return s.store.DeleteDocAnnotation(id)
}

// Diff is the line diff of a document between two commits (to "" = HEAD).
func (s *Service) Diff(projectKey, base, path, from, to string) (project.DocDiffResult, error) {
	p, cfg, err := s.proj(projectKey)
	if err != nil {
		return project.DocDiffResult{}, err
	}
	return project.DocDiff(cfg, p, base, path, from, to)
}

// ItemDiff is the diff of a flow's document between review round from and round to (to 0 =
// the document's HEAD now); the commits are the ones the rounds recorded.
func (s *Service) ItemDiff(id, path string, from, to int) (project.DocDiffResult, error) {
	item, ok, err := s.store.GetWorkItem(strings.TrimSpace(id))
	if err != nil {
		return project.DocDiffResult{}, err
	}
	if !ok {
		return project.DocDiffResult{}, jobstore.ErrWorkItemNotFound
	}
	rounds, err := s.store.ListReviewRounds(item.ID)
	if err != nil {
		return project.DocDiffResult{}, err
	}
	commitAt := func(n int) (string, error) {
		for _, r := range rounds {
			if r.Round == n {
				c := r.Docs[path]
				if c == "" {
					return "", ErrNoDocInRound
				}
				return c, nil
			}
		}
		return "", ErrNoRound
	}
	fromSHA, err := commitAt(from)
	if err != nil {
		return project.DocDiffResult{}, err
	}
	toSHA := ""
	if to > 0 {
		if toSHA, err = commitAt(to); err != nil {
			return project.DocDiffResult{}, err
		}
	}
	return s.Diff(item.ProjectKey, "", path, fromSHA, toSHA)
}
