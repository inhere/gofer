package job

import (
	"fmt"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/wsproto"
)

// checkAllowDetachWorker refuses allow_detach for a worker whose protocol cannot carry
// it: the worker would drop the field and end the job's descendants with the job. Like
// checkHostedWorker it is the admission-time courtesy; the dispatch-time check in the
// worker runner is the backstop for a worker whose version is not known yet.
func (s *Service) checkAllowDetachWorker(cfg *config.Config, req JobRequest) error {
	if !req.AllowDetach || !isWorkerRunner(cfg, req.Runner) || s.workers == nil {
		return nil
	}
	workerID := req.WorkerID
	if workerID == "" {
		workerID = cfg.Runners[req.Runner].WorkerID
	}
	if workerID == "" {
		return nil
	}
	caps, online := s.workers.Candidate(workerID)
	if !online || !caps.ProtocolKnown {
		return nil
	}
	if !wsproto.SupportsAllowDetach(caps.ProtocolVersion) {
		return fmt.Errorf("%w: worker %s speaks protocol v%d, allow_detach needs v%d; upgrade the worker or drop allow_detach",
			ErrInvalidRequest, workerID, caps.ProtocolVersion, wsproto.AllowDetachMinProtocolVersion)
	}
	return nil
}

// submittedDetail is the job.submitted event detail: the identity and routing fields,
// plus allow_detach when the job may leave processes behind (so the event log says it).
func submittedDetail(req *JobRequest) map[string]any {
	detail := map[string]any{
		"project":   req.ProjectKey,
		"agent":     req.Agent,
		"runner":    req.Runner,
		"caller_id": req.CallerID,
		"tags":      req.Tags,
	}
	if req.AllowDetach {
		detail["allow_detach"] = true
	}
	return detail
}
