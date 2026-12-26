package httpapi

import (
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/stage/note"
)

// stageBriefOf is the `stage` object of one session's view (see sessionView.Stage). It reads
// stored rows only — never a gate, never git — because the hooks read the view on every
// heartbeat. Nil when this server has no stage service or the session has nothing to show.
func (s *Server) stageBriefOf(a jobstore.AgentSession) *stagenote.Brief {
	svc := s.stages()
	if svc == nil {
		return nil
	}
	return svc.BriefForSession(a.SessionID, a.ProjectKey)
}

// stageBriefOfTurn is stageBriefOf for the answer a session's HOOK reads (the one it injects
// in front of the next turn): with no flow in progress it may also carry the one hint a
// document of the session's repository gives (internal/stage/dochint.go), and that hint is
// recorded as told — a web page reading the session must not use it up.
func (s *Server) stageBriefOfTurn(a jobstore.AgentSession) *stagenote.Brief {
	svc := s.stages()
	if svc == nil {
		return nil
	}
	return svc.BriefForTurn(a.SessionID, a.ProjectKey, a.Cwd)
}
