package httpapi

import (
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/stage/docreview"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
)

// The review annotation routes (design 2026-12-01-stage-review-and-visibility, part 1):
//
//	GET    /v1/projects/{key}/annotations?path=&base=&state=&work_item=&round=   list (one document, or the project)
//	POST   /v1/projects/{key}/annotations                                        create on a document
//	POST   /v1/projects/{key}/annotations/{id}/state {state: open|resolved}      resolve / reopen
//	DELETE /v1/projects/{key}/annotations/{id}
//	GET    /v1/projects/{key}/doc-diff?path=&base=&from=<sha>&to=<sha|HEAD>      document diff between two commits
//	GET    /v1/work-items/{id}/annotations?round=N&state=                        a flow's annotations of one review round
//	GET    /v1/work-items/{id}/review-rounds                                     the flow's review rounds and their document commits
//	GET    /v1/work-items/{id}/doc-diff?path=&from=<round>&to=<round>            document diff between two review rounds
//
// The business lives in internal/stage/docreview; this file binds requests and maps errors. Annotating
// is a person's act, so a job credential reaches only the reads (writes are default-denied by
// the SEC-01 allowlist); a worker token reaches nothing here.

type annotationHolder struct {
	once sync.Once
	svc  *docreview.Service
}

// annotations returns the annotation service; nil when this server has no metadata store.
func (s *Server) annotations() *docreview.Service {
	s.annotationSvc.once.Do(func() {
		if s.jobs == nil || s.jobs.Meta() == nil || s.projects == nil {
			return
		}
		s.annotationSvc.svc = docreview.New(docreview.Deps{
			Store:   s.jobs.Meta(),
			Config:  func() *config.Config { return s.projects.Config() },
			Project: s.projects.Get,
		})
	})
	return s.annotationSvc.svc
}

func (s *Server) annotationReady(c *rux.Context) (*docreview.Service, bool) {
	if !workNotAWorker(c) {
		return nil, false
	}
	svc := s.annotations()
	if svc == nil {
		writeError(c, http.StatusServiceUnavailable, "annotations unavailable", "no job store wired on this server")
		return nil, false
	}
	return svc, true
}

func writeAnnotationError(c *rux.Context, err error, what string) {
	switch {
	case errors.Is(err, project.ErrProjectNotLocal):
		writeError(c, http.StatusConflict, "project_not_local", "project runs on a worker; the server cannot read its files")
	case errors.Is(err, project.ErrForbiddenDoc):
		writeError(c, http.StatusForbidden, what+" failed", "only markdown documents under visible project paths may be used")
	case errors.Is(err, project.ErrBinary):
		writeError(c, http.StatusUnsupportedMediaType, "binary file", "file is not text")
	case errors.Is(err, project.ErrBadRevision):
		writeError(c, http.StatusBadRequest, what+" failed", "from and to must be commit ids (to may be HEAD)")
	case errors.Is(err, jobstore.ErrAnnotationInvalid), errors.Is(err, docreview.ErrNoDocInRound):
		writeError(c, http.StatusBadRequest, what+" failed", err.Error())
	case errors.Is(err, jobstore.ErrAnnotationNotFound), errors.Is(err, jobstore.ErrWorkItemNotFound),
		errors.Is(err, docreview.ErrNoRound), errors.Is(err, docreview.ErrUnknownProject), errors.Is(err, os.ErrNotExist):
		writeError(c, http.StatusNotFound, what+" failed", "not found")
	default:
		writeWorkError(c, err, what)
	}
}

// roundParam reads ?round=: absent = def, otherwise a non-negative number.
func roundParam(c *rux.Context, name string, def int) (int, bool) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		writeError(c, http.StatusBadRequest, "invalid "+name, name+" must be a non-negative number")
		return 0, false
	}
	return n, true
}

// GET /v1/projects/{key}/annotations
func (s *Server) handleListAnnotations(c *rux.Context) {
	svc, ok := s.annotationReady(c)
	if !ok {
		return
	}
	round, ok := roundParam(c, "round", -1)
	if !ok {
		return
	}
	list, err := svc.ListDoc(c.Param("key"), c.Query("base"), c.Query("path"), c.Query("state"), c.Query("work_item"), round)
	if err != nil {
		writeAnnotationError(c, err, "list annotations")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"annotations": list})
}

type annotationCreateReq struct {
	Path        string `json:"path"`
	Base        string `json:"base"`
	Quote       string `json:"quote"`
	Prefix      string `json:"prefix"`
	Suffix      string `json:"suffix"`
	Kind        string `json:"kind"`
	Body        string `json:"body"`
	Replacement string `json:"replacement"`
	WorkItemID  string `json:"work_item_id"`
}

// POST /v1/projects/{key}/annotations
func (s *Server) handleCreateAnnotation(c *rux.Context) {
	svc, ok := s.annotationReady(c)
	if !ok {
		return
	}
	var body annotationCreateReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if id := strings.TrimSpace(body.WorkItemID); id != "" && !s.requireResourceScope(c, "work_item", id) {
		return
	}
	a, err := svc.Create(docreview.CreateInput{
		Project: c.Param("key"), Base: body.Base, Path: body.Path, Quote: body.Quote, Prefix: body.Prefix,
		Suffix: body.Suffix, Kind: body.Kind, Body: body.Body, Replacement: body.Replacement,
		WorkItemID: body.WorkItemID, Author: workBy(c),
	})
	if err != nil {
		writeAnnotationError(c, err, "create annotation")
		return
	}
	c.JSON(http.StatusCreated, a)
}

type annotationStateReq struct {
	State string `json:"state"`
}

// POST /v1/projects/{key}/annotations/{id}/state
func (s *Server) handleAnnotationState(c *rux.Context) {
	svc, ok := s.annotationReady(c)
	if !ok {
		return
	}
	var body annotationStateReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	a, err := svc.SetState(c.Param("key"), c.Param("id"), strings.TrimSpace(body.State), workBy(c))
	if err != nil {
		writeAnnotationError(c, err, "set annotation state")
		return
	}
	c.JSON(http.StatusOK, a)
}

// DELETE /v1/projects/{key}/annotations/{id}
func (s *Server) handleDeleteAnnotation(c *rux.Context) {
	svc, ok := s.annotationReady(c)
	if !ok {
		return
	}
	if err := svc.Delete(c.Param("key"), c.Param("id")); err != nil {
		writeAnnotationError(c, err, "delete annotation")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"deleted": c.Param("id")})
}

// GET /v1/projects/{key}/doc-diff
func (s *Server) handleProjectDocDiff(c *rux.Context) {
	svc, ok := s.annotationReady(c)
	if !ok {
		return
	}
	res, err := svc.Diff(c.Param("key"), c.Query("base"), c.Query("path"), c.Query("from"), c.Query("to"))
	if err != nil {
		writeAnnotationError(c, err, "doc diff")
		return
	}
	c.JSON(http.StatusOK, res)
}

// GET /v1/work-items/{id}/annotations?round=N&state=
func (s *Server) handleItemAnnotations(c *rux.Context) {
	svc, ok := s.annotationReady(c)
	if !ok {
		return
	}
	round, ok := roundParam(c, "round", -1)
	if !ok {
		return
	}
	round, list, err := svc.ListItem(c.Param("id"), round, c.Query("state"))
	if err != nil {
		writeAnnotationError(c, err, "list annotations")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"round": round, "annotations": list})
}

// GET /v1/work-items/{id}/review-rounds
func (s *Server) handleReviewRounds(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	list, err := svc.ReviewRounds(c.Param("id"))
	if err != nil {
		writeStageError(c, err, "review rounds")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"rounds": list})
}

// GET /v1/work-items/{id}/doc-diff?path=&from=<round>&to=<round>
func (s *Server) handleItemDocDiff(c *rux.Context) {
	svc, ok := s.annotationReady(c)
	if !ok {
		return
	}
	from, ok := roundParam(c, "from", 0)
	if !ok {
		return
	}
	to, ok := roundParam(c, "to", 0)
	if !ok {
		return
	}
	res, err := svc.ItemDiff(c.Param("id"), c.Query("path"), from, to)
	if err != nil {
		writeAnnotationError(c, err, "doc diff")
		return
	}
	c.JSON(http.StatusOK, res)
}
