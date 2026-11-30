package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gookit/rux/v2"
)

// planWatchReq is the optional body of POST /v1/plans/{id}/pause: reason says why the
// plan is held, until (unix seconds, a numeric string, or an RFC 3339 time) says when to
// look at it again.
type planWatchReq struct {
	Reason string
	Until  int64
}

// readPlanWatchBody reads the optional pause body. An empty body is a plain pause. On a
// malformed body it writes the 400 and returns false.
func readPlanWatchBody(c *rux.Context) (planWatchReq, bool) {
	var out planWatchReq
	raw, err := io.ReadAll(io.LimitReader(c.Req.Body, 64<<10))
	if err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return out, false
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return out, true
	}
	var body struct {
		Until  any    `json:"until"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return out, false
	}
	out.Reason = body.Reason
	until, ok := parsePlanWatchUntil(body.Until)
	if !ok {
		writeError(c, http.StatusBadRequest, "invalid until", "until must be unix seconds or an RFC 3339 time")
		return out, false
	}
	out.Until = until
	return out, true
}

// parsePlanWatchUntil reads the until field: absent / null / 0 / "" is no deadline.
func parsePlanWatchUntil(v any) (int64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, true
	case float64:
		if x < 0 || x != float64(int64(x)) {
			return 0, false
		}
		return int64(x), true
	case string:
		x = strings.TrimSpace(x)
		if x == "" {
			return 0, true
		}
		if n, err := strconv.ParseInt(x, 10, 64); err == nil && n >= 0 {
			return n, true
		}
		if t, err := time.Parse(time.RFC3339, x); err == nil {
			return t.Unix(), true
		}
	}
	return 0, false
}
