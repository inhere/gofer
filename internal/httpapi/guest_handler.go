package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/guest"
	"github.com/inhere/gofer/internal/guest/page"
	"github.com/inhere/gofer/internal/i18n"
)

// The guest chat's visitor side (design 2026-12-09-guest-chat-design.md「接口」「授权与隔离」「token
// 与传输」). These routes sit outside /v1: no caller is ever resolved for them, the invite or member
// token — read from the Authorization header ONLY, never from the query — is the credential, and
// every handler derives (group, member) from that token through guest.Service.Authenticate. The
// group in the path, and any name in a body, take no part in authorization.
//
// There is deliberately no CORS handling here, and nothing reads clientIP: that helper trusts
// X-Forwarded-For, which a visitor controls. The join limiter and the guest_events trail get the
// connection's RemoteAddr.

const (
	// guestJSONLimit bounds a visitor's JSON body: a 64 KB message plus the worst-case JSON
	// escaping of it and the envelope.
	guestJSONLimit = 512 << 10
	// guestSmallLimit bounds the small bodies (join, leave, tickets).
	guestSmallLimit = 4 << 10
	// guestFileSlack is added to the file quota when the upload body is capped: the service
	// itself answers 413 for a file over the quota, the cap only stops a runaway body.
	guestFileSlack = 4 << 10
	// guestCSP is the Content-Security-Policy of every page and attachment the visitor side serves.
	guestCSP = "default-src 'self'"
)

// registerGuestVisitorRoutes mounts the visitor routes (declared in routeDecls). They are always
// mounted; every handler answers 404 while the feature is off.
func (s *Server) registerGuestVisitorRoutes(r *rux.Router) {
	r.GET("/g/guest.js", s.handleGuestAsset("application/javascript; charset=utf-8", page.JS))
	r.GET("/g/guest.css", s.handleGuestAsset("text/css; charset=utf-8", page.CSS))
	r.GET("/g/{group}", s.handleGuestInfo)
	r.POST("/g/{group}/join", s.handleGuestJoin)
	r.POST("/g/{group}/messages", s.handleGuestPost)
	r.GET("/g/{group}/messages", s.handleGuestMessages)
	r.GET("/g/{group}/ws", s.handleGuestWS)
	r.POST("/g/{group}/files", s.handleGuestUpload)
	r.GET("/g/{group}/files/{fid}", s.handleGuestDownload)
	r.POST("/g/{group}/leave", s.handleGuestLeave)
	r.POST("/g/{group}/view-ticket", s.handleGuestViewTicket)
	r.POST("/g/{group}/session", s.handleGuestSession)
}

// guestOn reports whether the guest chat is wired and enabled; otherwise it answers 404.
func (s *Server) guestOn(c *rux.Context) bool {
	if s.guest != nil && (s.guestCfg == nil || s.guestCfg().Enabled) {
		return true
	}
	writeError(c, http.StatusNotFound, "not found", "")
	return false
}

// guestSettings is the live `guest:` block.
func (s *Server) guestSettings() (baseURL string) {
	if s.guestCfg != nil {
		return s.guestCfg().BaseURL
	}
	return ""
}

// guestBase is the base address links are built with: guest.base_url, else what this request
// reached the server by.
func (s *Server) guestBase(c *rux.Context) string {
	if b := s.guestSettings(); b != "" {
		return b
	}
	scheme := "http"
	if c.Req.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + c.Req.Host
}

// guestStatus maps a guest domain error to its HTTP status.
func guestStatus(err error) int {
	var maxBytes *http.MaxBytesError
	switch {
	case errors.Is(err, guest.ErrNotFound), errors.Is(err, guest.ErrDisabled):
		return http.StatusNotFound
	case errors.Is(err, guest.ErrUnauthorized):
		return http.StatusUnauthorized
	case errors.Is(err, guest.ErrGone):
		return http.StatusGone
	case errors.Is(err, guest.ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, guest.ErrQuota), errors.As(err, &maxBytes):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, guest.ErrRateLimited):
		return http.StatusTooManyRequests
	case errors.Is(err, guest.ErrSessionUnavailable):
		return http.StatusConflict
	case errors.Is(err, guest.ErrSecretOutbound):
		return http.StatusUnprocessableEntity
	case errors.Is(err, guest.ErrInvalidInput), errors.Is(err, guest.ErrFileInvalid):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// writeGuestError answers a guest domain error: its status, its localized one-line message, and
// the detail of the error itself. An error that is not a guest error is a 500 that says nothing.
// A secret refusal also lists the names of the rules it matched (never the matched text).
func (s *Server) writeGuestError(c *rux.Context, err error) {
	status := guestStatus(err)
	if status == http.StatusInternalServerError {
		slog.Warn("httpapi: guest request failed", "route", c.Req.Method+" "+c.Req.URL.Path, "error", err)
		writeError(c, status, "guest request failed", "")
		return
	}
	msg := err.Error()
	var ge *guest.Error
	if errors.As(err, &ge) {
		msg = i18n.T(s.requestLang(c), ge.Key)
	}
	var se *guest.SecretError
	if errors.As(err, &se) {
		noteAuditError(c, status, msg)
		c.JSON(status, map[string]any{"error": msg, "detail": err.Error(), "rules": se.Rules})
		return
	}
	writeError(c, status, msg, err.Error())
}

// guestDecode reads a JSON body of at most max bytes. An empty body leaves v untouched when
// allowEmpty. It answers the error itself and returns false when the body is not usable.
func (s *Server) guestDecode(c *rux.Context, max int64, v any, allowEmpty bool) bool {
	c.Req.Body = http.MaxBytesReader(c.Resp, c.Req.Body, max)
	err := json.NewDecoder(c.Req.Body).Decode(v)
	switch {
	case err == nil:
		return true
	case errors.Is(err, io.EOF) && allowEmpty:
		return true
	}
	var maxBytes *http.MaxBytesError
	if errors.As(err, &maxBytes) {
		writeError(c, http.StatusRequestEntityTooLarge, "request body too large", "")
		return false
	}
	writeError(c, http.StatusBadRequest, "invalid request body", "")
	return false
}

// guestToken reads the token of the request from the Authorization header. The query string is
// never consulted: a token in a URL would end up in access logs and Referer headers.
func guestToken(c *rux.Context) (string, bool) { return bearerToken(c.Req.Header.Get("Authorization")) }

// guestAuth authenticates a member request: it answers 401 / 410 itself and returns false unless
// the member token belongs to the group of the path.
func (s *Server) guestAuth(c *rux.Context) (guest.Group, guest.Member, bool) {
	tok, ok := guestToken(c)
	if !ok {
		writeError(c, http.StatusUnauthorized, i18n.T(s.requestLang(c), guest.ErrUnauthorized.Key), "")
		return guest.Group{}, guest.Member{}, false
	}
	g, m, err := s.guest.Authenticate(c.Req.Context(), c.Param("group"), tok)
	if err != nil {
		s.writeGuestError(c, err)
		return guest.Group{}, guest.Member{}, false
	}
	return g, m, true
}

// setGuestHeaders is the header set of everything the visitor side serves as a document.
func setGuestHeaders(h http.Header) {
	h.Set("Content-Security-Policy", guestCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
}

// handleGuestInfo is GET /g/{group}: the visitor page for a browser, the plain-text usage note
// for anything else. Nothing about the group is read — a group that exists and one that does not
// get the same answer.
func (s *Server) handleGuestInfo(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	h := c.Resp.Header()
	setGuestHeaders(h)
	if strings.Contains(c.Req.Header.Get("Accept"), "text/html") {
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = c.Resp.Write(page.HTML)
		return
	}
	h.Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(c.Resp, page.Usage(s.guestBase(c)))
}

// handleGuestAsset serves one of the page's two same-origin files.
func (s *Server) handleGuestAsset(contentType string, body []byte) rux.HandlerFunc {
	return func(c *rux.Context) {
		if !s.guestOn(c) {
			return
		}
		h := c.Resp.Header()
		setGuestHeaders(h)
		h.Set("Content-Type", contentType)
		_, _ = c.Resp.Write(body)
	}
}

type guestJoinReq struct {
	Name   string `json:"name"`
	Client string `json:"client"`
}

// guestMemberView is a member as the visitor sees themself.
type guestSelfView struct {
	GroupID   string `json:"group"`
	Title     string `json:"title"`
	ExpiresAt int64  `json:"expires_at"`
	MemberID  string `json:"member"`
	Name      string `json:"name"`
	Token     string `json:"token,omitempty"`
}

// handleGuestJoin is POST /g/{group}/join: the invite token in the Authorization header buys a
// member token. The limiter is keyed by the group and by RemoteAddr.
func (s *Server) handleGuestJoin(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	var req guestJoinReq
	if !s.guestDecode(c, guestSmallLimit, &req, true) {
		return
	}
	tok, ok := guestToken(c)
	if !ok {
		writeError(c, http.StatusUnauthorized, i18n.T(s.requestLang(c), guest.ErrUnauthorized.Key), "")
		return
	}
	client := req.Client
	if client == "" {
		client = c.Req.UserAgent()
	}
	groupID := c.Param("group")
	// The source address is the connection's (RemoteAddr), never X-Forwarded-For: the join limiter
	// and the guest_events trail must not be steerable by the visitor.
	m, plain, err := s.guest.Join(c.Req.Context(), groupID, tok, req.Name, client, remoteHost(c.Req.RemoteAddr))
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	g, err := s.guest.GetGroup(c.Req.Context(), groupID)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, guestSelfView{GroupID: g.ID, Title: g.Title, ExpiresAt: g.ExpiresAt, MemberID: m.ID, Name: m.Name, Token: plain})
}

// guestVisitorMsg is a message as a visitor sees it: their own, the owner side's replies and the
// system lines of their conversation. The owner's caller id and the secret marks stay on the owner side.
type guestVisitorMsg struct {
	ID    int64           `json:"id"`
	Dir   string          `json:"dir"`
	Text  string          `json:"text"`
	Files []guest.FileRef `json:"files,omitempty"`
	At    int64           `json:"at"`
}

func visitorMessages(msgs []guest.Message) []guestVisitorMsg {
	out := make([]guestVisitorMsg, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, guestVisitorMsg{ID: m.ID, Dir: m.Dir, Text: m.Text, Files: m.Files, At: m.CreatedAt})
	}
	return out
}

type guestPostReq struct {
	Text  string   `json:"text"`
	Files []string `json:"files"`
}

// handleGuestPost is POST /g/{group}/messages.
func (s *Server) handleGuestPost(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	g, m, ok := s.guestAuth(c)
	if !ok {
		return
	}
	var req guestPostReq
	if !s.guestDecode(c, guestJSONLimit, &req, false) {
		return
	}
	msg, err := s.guest.PostIn(c.Req.Context(), g, m, req.Text, req.Files)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusCreated, map[string]any{"id": msg.ID, "at": msg.CreatedAt})
}

// handleGuestMessages is GET /g/{group}/messages?after=&wait=: the member's own conversation, as a
// long poll when wait is given.
func (s *Server) handleGuestMessages(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	g, m, ok := s.guestAuth(c)
	if !ok {
		return
	}
	after, _ := strconv.ParseInt(c.Req.URL.Query().Get("after"), 10, 64)
	wait, _ := strconv.Atoi(c.Req.URL.Query().Get("wait"))
	var msgs []guest.Message
	var err error
	if wait > 0 {
		c.Set(ctxSlowExempt, true)
		msgs, err = s.guest.Wait(c.Req.Context(), g, m.ID, after, time.Duration(wait)*time.Second)
	} else {
		msgs, err = s.guest.List(c.Req.Context(), g, m.ID, after, false)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"messages": visitorMessages(msgs)})
}

// guestWSGone is the close code of a websocket whose group or member ended (410, as a frame).
const guestWSGone = websocket.StatusCode(4410)

// handleGuestWS is GET /g/{group}/ws: pushes the member's new messages as JSON text frames to a
// CLI client. The token is the Authorization header of the handshake; a browser cannot send one,
// so the page uses the long poll. When the group or member ends the socket gets a close frame.
func (s *Server) handleGuestWS(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	g, m, ok := s.guestAuth(c)
	if !ok {
		return
	}
	after, _ := strconv.ParseInt(c.Req.URL.Query().Get("after"), 10, 64)
	sock, err := s.guest.OpenSocket(c.Req.Context(), g, m.ID)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	defer sock.Close()
	conn, err := websocket.Accept(c.Resp, c.Req, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := conn.CloseRead(c.Req.Context())
	for {
		msgs, err := sock.Next(ctx, after)
		if err != nil {
			switch {
			case errors.Is(err, guest.ErrGone), errors.Is(err, guest.ErrNotFound):
				_ = conn.Close(guestWSGone, "gone")
			case ctx.Err() == nil:
				_ = conn.Close(websocket.StatusInternalError, "error")
			}
			return
		}
		body, _ := json.Marshal(map[string]any{"messages": visitorMessages(msgs)})
		wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
		err = conn.Write(wctx, websocket.MessageText, body)
		cancel()
		if err != nil {
			return
		}
		after = msgs[len(msgs)-1].ID
	}
}

// handleGuestUpload is POST /g/{group}/files?name=: the body is the file itself.
func (s *Server) handleGuestUpload(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	g, m, ok := s.guestAuth(c)
	if !ok {
		return
	}
	c.Req.Body = http.MaxBytesReader(c.Resp, c.Req.Body, g.Limits.MaxFile+guestFileSlack)
	ref, err := s.guest.SaveFile(c.Req.Context(), g, m, c.Req.URL.Query().Get("name"), c.Req.Body)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusCreated, ref)
}

// writeGuestFile serves a stored attachment: always text/plain, always a download, never sniffed.
func writeGuestFile(c *rux.Context, ref guest.FileRef, body io.Reader) {
	h := c.Resp.Header()
	setGuestHeaders(h)
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": ref.Name}))
	h.Set("Content-Length", strconv.FormatInt(ref.Size, 10))
	_, _ = io.Copy(c.Resp, body)
}

// handleGuestDownload is GET /g/{group}/files/{fid}: only a file of the member's own conversation.
func (s *Server) handleGuestDownload(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	g, m, ok := s.guestAuth(c)
	if !ok {
		return
	}
	ref, rc, err := s.guest.OpenFile(c.Req.Context(), g, m.ID, false, c.Param("fid"))
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	defer rc.Close()
	writeGuestFile(c, ref, rc)
}

// handleGuestLeave is POST /g/{group}/leave.
func (s *Server) handleGuestLeave(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	g, m, ok := s.guestAuth(c)
	if !ok {
		return
	}
	if err := s.guest.Leave(c.Req.Context(), g, m); err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"left": true})
}

// handleGuestViewTicket is POST /g/{group}/view-ticket: a member trades their token for a 60
// second, one-time ticket, so `gofer guest view` can open the page without the token in the URL.
func (s *Server) handleGuestViewTicket(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	g, m, ok := s.guestAuth(c)
	if !ok {
		return
	}
	ticket, err := s.guest.IssueViewTicket(c.Req.Context(), g, m)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"ticket": ticket, "expires_in": int(guest.ViewTicketTTL / time.Second),
		"url": s.guestBase(c) + "/g/" + g.ID + "#" + ticket})
}

// handleGuestSession is POST /g/{group}/session: the page trades the ticket (Authorization
// header) for a member session token.
func (s *Server) handleGuestSession(c *rux.Context) {
	if !s.guestOn(c) {
		return
	}
	tok, ok := guestToken(c)
	if !ok {
		writeError(c, http.StatusUnauthorized, i18n.T(s.requestLang(c), guest.ErrUnauthorized.Key), "")
		return
	}
	groupID := c.Param("group")
	m, plain, err := s.guest.RedeemViewTicket(c.Req.Context(), groupID, tok)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	g, err := s.guest.GetGroup(c.Req.Context(), groupID)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, guestSelfView{GroupID: g.ID, Title: g.Title, ExpiresAt: g.ExpiresAt, MemberID: m.ID, Name: m.Name, Token: plain})
}
