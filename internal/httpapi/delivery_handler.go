package httpapi

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// deliveryURLRE matches http(s) URLs embedded in last_error so webhook paths and query
// tokens (e.g. DingTalk access_token / sign or Feishu hook token) are stripped before
// exposing the error string on GET /v1/notify/deliveries/{id}.
var deliveryURLRE = regexp.MustCompile(`https?://[^\s"'<>]+`)

// DeliveryStatusView is the redacted read-only status of one outbound notification
// delivery (GET /v1/notify/deliveries/{id}, GitHub #51). It deliberately omits the
// message body and strips path/query secrets from webhook URLs.
type DeliveryStatusView struct {
	ID          int64  `json:"id"`
	EventType   string `json:"event_type,omitempty"`
	JobID       string `json:"job_id,omitempty"`
	EventSeq    int64  `json:"event_seq,omitempty"`
	Target      string `json:"target"`
	Status      string `json:"status"`
	Attempts    int    `json:"attempts"`
	NextRetryAt int64  `json:"next_retry_at"`
	LastError   string `json:"last_error,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
}

func redactDeliveryTarget(target string) string {
	trimmed := strings.TrimSpace(target)
	if _, ok := config.EventHookName(trimmed); ok {
		return trimmed
	}
	if u, err := url.Parse(trimmed); err == nil && u.Scheme != "" && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return trimmed
}

func redactDeliveryError(rawErr string) string {
	if rawErr == "" {
		return ""
	}
	return deliveryURLRE.ReplaceAllStringFunc(rawErr, func(match string) string {
		// Preserve trailing punctuation that is part of error wrapping (e.g. `https://host/path: status 500`).
		trimmed := strings.TrimRight(match, ":,;.)]}")
		suffix := match[len(trimmed):]
		return redactDeliveryTarget(trimmed) + suffix
	})
}

func deliveryStatusView(d jobstore.Delivery) DeliveryStatusView {
	return DeliveryStatusView{
		ID:          d.ID,
		EventType:   d.EventType,
		JobID:       d.JobID,
		EventSeq:    d.EventSeq,
		Target:      redactDeliveryTarget(d.Target),
		Status:      d.Status,
		Attempts:    d.Attempts,
		NextRetryAt: d.NextRetryAt,
		LastError:   redactDeliveryError(d.LastError),
		CreatedAt:   d.CreatedAt,
		UpdatedAt:   d.UpdatedAt,
	}
}

// handleGetDelivery serves GET /v1/notify/deliveries/{id}: a redacted, body-free
// status view of any outbound notification delivery (job, session, or work item) keyed
// by its delivery id (GOFER_DELIVERY_ID).
func (s *Server) handleGetDelivery(c *rux.Context) {
	rawID := strings.TrimSpace(c.Param("id"))
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		writeError(c, http.StatusBadRequest, "invalid delivery id", "delivery id must be a positive integer")
		return
	}
	d, found, err := s.jobs.GetDelivery(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "get delivery failed", err.Error())
		return
	}
	if !found {
		writeError(c, http.StatusNotFound, "delivery not found", "no delivery with id "+rawID)
		return
	}
	c.JSON(http.StatusOK, deliveryStatusView(d))
}

// handleListDeliveries returns a job's E14 webhook deliveries (read-only
// visibility, P2-d). An unknown job id is a 404 (consistent with handleGetJob /
// handleListEvents). The list is always a non-nil array, so an empty result
// serialises as {"deliveries":[]}.
func (s *Server) handleListDeliveries(c *rux.Context) {
	id := c.Param("id")
	res, ok := s.jobs.Get(id)
	if !ok {
		writeError(c, http.StatusNotFound, "unknown job", "no job with id "+id)
		return
	}
	if !s.mayReadJob(c, res) {
		s.denyJobAction(c, authz.PermJobReadOthers)
		return
	}
	deliveries, err := s.jobs.ListDeliveriesByJob(id)
	if err != nil {
		writeError(c, http.StatusInternalServerError, "list deliveries failed", err.Error())
		return
	}
	if deliveries == nil {
		deliveries = []jobstore.Delivery{}
	}
	c.JSON(http.StatusOK, map[string]any{"deliveries": deliveries})
}
