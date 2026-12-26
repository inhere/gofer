package httpapi

import (
	"errors"
	"net/http"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/notify/webpush"
	"github.com/inhere/gofer/internal/waitnotice"
)

type WebPushService interface {
	PublicKey() (string, error)
	Subscribe(callerID string, input webpush.SubscriptionInput, userAgent string) (jobstore.PushSubscription, error)
	ListSubscriptions(callerID string) ([]jobstore.PushSubscription, error)
	DeleteSubscription(callerID, endpoint string) (bool, error)
	QueueTestIn(lang i18n.Lang, callerID string) (int, error)
	Act(token, option string) (job.Interaction, error)
	NotifyWaiting(n waitnotice.Notice)
}

type deletePushSubscriptionReq struct {
	Endpoint string `json:"endpoint"`
}

type pushActionReq struct {
	Token  string `json:"token"`
	Option string `json:"option"`
}

type pushSubscriptionView struct {
	Endpoint  string `json:"endpoint"`
	UserAgent string `json:"user_agent"`
	CreatedAt int64  `json:"created_at"`
	LastOKAt  int64  `json:"last_ok_at"`
}

func (s *Server) handlePushPublicKey(c *rux.Context) {
	if !s.pushUserCaller(c) {
		return
	}
	if s.push == nil {
		writeError(c, http.StatusServiceUnavailable, "web push unavailable", "web push service is not wired")
		return
	}
	publicKey, err := s.push.PublicKey()
	if err != nil {
		writeError(c, http.StatusInternalServerError, "load VAPID public key failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, map[string]string{"public_key": publicKey})
}

func (s *Server) handleListPushSubscriptions(c *rux.Context) {
	if !s.pushUserCaller(c) {
		return
	}
	if s.push == nil {
		writeError(c, http.StatusServiceUnavailable, "web push unavailable", "web push service is not wired")
		return
	}
	rows, err := s.push.ListSubscriptions(callerFromCtx(c))
	if err != nil {
		writeError(c, http.StatusInternalServerError, "list push subscriptions failed", err.Error())
		return
	}
	views := make([]pushSubscriptionView, 0, len(rows))
	for _, row := range rows {
		views = append(views, pushSubscriptionView{
			Endpoint: row.Endpoint, UserAgent: row.UserAgent,
			CreatedAt: row.CreatedAt, LastOKAt: row.LastOKAt,
		})
	}
	c.JSON(http.StatusOK, map[string]any{"subscriptions": views})
}

func (s *Server) handleCreatePushSubscription(c *rux.Context) {
	if !s.pushUserCaller(c) {
		return
	}
	if s.push == nil {
		writeError(c, http.StatusServiceUnavailable, "web push unavailable", "web push service is not wired")
		return
	}
	var body webpush.SubscriptionInput
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	sub, err := s.push.Subscribe(callerFromCtx(c), body, c.Req.UserAgent())
	if err != nil {
		writeError(c, http.StatusBadRequest, "register push subscription failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, pushSubscriptionView{
		Endpoint: sub.Endpoint, UserAgent: sub.UserAgent,
		CreatedAt: sub.CreatedAt, LastOKAt: sub.LastOKAt,
	})
}

func (s *Server) handleDeletePushSubscription(c *rux.Context) {
	if !s.pushUserCaller(c) {
		return
	}
	if s.push == nil {
		writeError(c, http.StatusServiceUnavailable, "web push unavailable", "web push service is not wired")
		return
	}
	var body deletePushSubscriptionReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	deleted, err := s.push.DeleteSubscription(callerFromCtx(c), body.Endpoint)
	if err != nil {
		writeError(c, http.StatusBadRequest, "delete push subscription failed", err.Error())
		return
	}
	if !deleted {
		writeError(c, http.StatusNotFound, "push subscription not found", "no subscription for this caller and endpoint")
		return
	}
	c.JSON(http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleTestPush(c *rux.Context) {
	if !s.pushUserCaller(c) {
		return
	}
	if s.push == nil {
		writeError(c, http.StatusServiceUnavailable, "web push unavailable", "web push service is not wired")
		return
	}
	queued, err := s.push.QueueTestIn(s.requestLang(c), callerFromCtx(c))
	if err != nil {
		if errors.Is(err, webpush.ErrNoSubscriptions) {
			writeError(c, http.StatusConflict, "no push subscription", err.Error())
			return
		}
		writeError(c, http.StatusInternalServerError, "queue test push failed", err.Error())
		return
	}
	c.JSON(http.StatusAccepted, map[string]int{"queued": queued})
}

// handlePushAction is intentionally outside the bearer-authenticated route
// group. Its one-time HMAC token is the sole credential.
func (s *Server) handlePushAction(c *rux.Context) {
	if s.push == nil {
		writeError(c, http.StatusServiceUnavailable, "web push unavailable", "web push service is not wired")
		return
	}
	// The route is outside the bearer group, so cap what an anonymous caller
	// can make the server read before the token is verified.
	c.Req.Body = http.MaxBytesReader(c.Resp, c.Req.Body, 8<<10)
	var body pushActionReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	interaction, err := s.push.Act(body.Token, body.Option)
	if err != nil {
		switch {
		case errors.Is(err, webpush.ErrActionUnauthorized):
			writeError(c, http.StatusUnauthorized, "invalid push action token", "signature or token format is invalid")
		case errors.Is(err, webpush.ErrActionForbidden):
			// 旁路关闭（设计 §3「有意不保持现状」3）：按钮的兑现重新校验 interaction.answer，
			// 签发后被撤销的权限在这里失效。
			writeError(c, http.StatusForbidden, "push action not permitted for this caller",
				"the notification's caller needs the `"+authz.PermInteractionAnswer+"` permission to answer an interaction from a push button")
		case errors.Is(err, webpush.ErrActionOption):
			writeError(c, http.StatusBadRequest, "push action option not allowed", err.Error())
		case errors.Is(err, webpush.ErrActionExpired), errors.Is(err, webpush.ErrActionUsed),
			errors.Is(err, job.ErrInteractionState), errors.Is(err, job.ErrJobTerminal),
			errors.Is(err, job.ErrUnknownInteraction), errors.Is(err, job.ErrUnknownJob):
			writeError(c, http.StatusConflict, "push action is no longer available", err.Error())
		default:
			writeError(c, http.StatusInternalServerError, "push action failed", err.Error())
		}
		return
	}
	c.JSON(http.StatusOK, interaction)
}

// pushUserCaller keeps the browser-push MANAGEMENT routes user-only, which is what the
// pre-migration handler did and what their declarations (Public) leave in place: no router
// category expresses 「user 类调用方，无权限要求」 other than Public, so the caller-kind rule stays
// here while the ACTION BUTTONS of a notification are the permission-gated part (checked in
// internal/notify/webpush at mint and redeem time).
func (s *Server) pushUserCaller(c *rux.Context) bool {
	if callerKindFromCtx(c) == callerKindUser {
		return true
	}
	writeError(c, http.StatusForbidden, "push management requires a user caller", "worker and job credentials cannot manage browser push")
	return false
}
