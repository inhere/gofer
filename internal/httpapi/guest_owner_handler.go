package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/guest"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// The guest chat's owner side: /v1/guest-groups* (design 2026-12-09-guest-chat-design.md「接口」「授权与
// 隔离」). Both kinds of route — management and collaboration — are for a USER caller that opened
// the group, or root. A job credential is refused with 403 in guestOwnerCaller, a read included
// (job GET passes the job-credential middleware by default, and Require(guest.manage) does not
// govern a job), so none of these routes is on jobWriteAllowlist. X-Gofer-Session-Id only
// annotates who acted (guest.Actor.Session); it takes no part in any decision.

// registerGuestOwnerRoutes mounts the owner routes inside the /v1 group.
func (s *Server) registerGuestOwnerRoutes(r *rux.Router) {
	r.POST("/guest-groups", s.handleGuestOpen)
	r.GET("/guest-groups", s.handleGuestList)
	r.GET("/guest-groups/{id}", s.handleGuestShow)
	r.GET("/guest-groups/{id}/messages", s.handleGuestOwnerMessages)
	r.POST("/guest-groups/{id}/read", s.handleGuestRead)
	r.GET("/guest-groups/{id}/files/{fid}", s.handleGuestOwnerDownload)
	r.POST("/guest-groups/{id}/files", s.handleGuestOwnerUpload)
	r.POST("/guest-groups/{id}/reply", s.handleGuestReply)
	r.POST("/guest-groups/{id}/view-ticket", s.handleGuestOwnerViewTicket)
	r.POST("/guest-groups/{id}/renew", s.handleGuestRenew)
	r.POST("/guest-groups/{id}/rebind", s.handleGuestRebind)
	r.POST("/guest-groups/{id}/reset-invite", s.handleGuestResetInvite)
	r.POST("/guest-groups/{id}/close", s.handleGuestClose)
	r.DELETE("/guest-groups/{id}", s.handleGuestDelete)
	r.POST("/guest-groups/{id}/members/{m}/kick", s.handleGuestKick)
}

// guestOwnerCaller admits the request: the feature on, a user-class caller with an identity. A job
// credential, a worker token and an anonymous request (no-token deployment) get 403.
func (s *Server) guestOwnerCaller(c *rux.Context) (string, bool) {
	if !s.guestOn(c) {
		return "", false
	}
	if callerKindFromCtx(c) != callerKindUser {
		writeError(c, http.StatusForbidden, "guest groups are for user callers",
			"a job credential or worker token cannot use the guest group API: it is for the caller that opened the group (or root)")
		return "", false
	}
	caller := callerFromCtx(c)
	if caller == "" {
		writeError(c, http.StatusForbidden, "guest groups need an authenticated caller",
			"this server runs without caller tokens, so a group would have no owner")
		return "", false
	}
	return caller, true
}

// guestOwnerGroup resolves {id}: admitted caller, then the group, which only its owner and root see
// (anything else is the same 404 as a group that does not exist).
func (s *Server) guestOwnerGroup(c *rux.Context) (guest.Group, string, bool) {
	caller, ok := s.guestOwnerCaller(c)
	if !ok {
		return guest.Group{}, "", false
	}
	g, err := s.guest.GetGroup(c.Req.Context(), c.Param("id"))
	if err != nil {
		s.writeGuestError(c, err)
		return guest.Group{}, "", false
	}
	if g.Owner != caller && !s.callerIsRootAdmin(c) {
		s.writeGuestError(c, guest.ErrNotFound)
		return guest.Group{}, "", false
	}
	return g, caller, true
}

func (s *Server) guestActor(c *rux.Context, caller string) guest.Actor {
	return guest.Actor{Caller: caller, Session: requestSessionID(c)}
}

// guestMember finds a member of the group by id or by name.
func (s *Server) guestMember(c *rux.Context, g guest.Group, ref string) (guest.Member, bool) {
	members, err := s.guest.ListMembers(c.Req.Context(), g.ID)
	if err != nil {
		s.writeGuestError(c, err)
		return guest.Member{}, false
	}
	for _, m := range members {
		if ref != "" && (m.ID == ref || m.Name == ref) {
			return m, true
		}
	}
	s.writeGuestError(c, guest.ErrNotFound)
	return guest.Member{}, false
}

// ---- views ----

type guestGroupView struct {
	ID          string       `json:"id"`
	Title       string       `json:"title"`
	Project     string       `json:"project"`
	SessionID   string       `json:"session_id"`
	Owner       string       `json:"owner"`
	Status      string       `json:"status"`
	Open        bool         `json:"open"`
	CloseReason string       `json:"close_reason,omitempty"`
	CreatedAt   int64        `json:"created_at"`
	ExpiresAt   int64        `json:"expires_at"`
	ClosedAt    int64        `json:"closed_at,omitempty"`
	Limits      guest.Limits `json:"limits"`
	Members     int          `json:"members"`
}

type guestMemberView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	ClientInfo string `json:"client_info,omitempty"`
	IP         string `json:"ip,omitempty"`
	JoinedAt   int64  `json:"joined_at"`
	LeftAt     int64  `json:"left_at,omitempty"`
	Unread     int    `json:"unread"`
}

type guestOwnerMsg struct {
	ID         int64           `json:"id"`
	Member     string          `json:"member"`
	MemberName string          `json:"member_name,omitempty"`
	Dir        string          `json:"dir"`
	Text       string          `json:"text"`
	Files      []guest.FileRef `json:"files,omitempty"`
	Author     string          `json:"author,omitempty"`
	SecretHit  []string        `json:"secret_hit,omitempty"`
	At         int64           `json:"at"`
	ReadAt     int64           `json:"read_at,omitempty"`
}

func (s *Server) groupView(g guest.Group, members int) guestGroupView {
	return guestGroupView{ID: g.ID, Title: g.Title, Project: g.Project, SessionID: g.SessionID, Owner: g.Owner,
		Status: g.Status, Open: g.Open(s.authNow()), CloseReason: g.CloseReason, CreatedAt: g.CreatedAt, ExpiresAt: g.ExpiresAt,
		ClosedAt: g.ClosedAt, Limits: g.Limits, Members: members}
}

func (s *Server) activeMembers(c *rux.Context, groupID string) []guest.Member {
	all, err := s.guest.ListMembers(c.Req.Context(), groupID)
	if err != nil {
		return nil
	}
	out := all[:0:0]
	for _, m := range all {
		if m.Status == jobstore.GuestMemberActive {
			out = append(out, m)
		}
	}
	return out
}

func (s *Server) ownerMessages(c *rux.Context, groupID string, msgs []guest.Message) []guestOwnerMsg {
	names := map[string]string{}
	if members, err := s.guest.ListMembers(c.Req.Context(), groupID); err == nil {
		for _, m := range members {
			names[m.ID] = m.Name
		}
	}
	out := make([]guestOwnerMsg, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, guestOwnerMsg{ID: m.ID, Member: m.MemberID, MemberName: names[m.MemberID], Dir: m.Dir, Text: m.Text,
			Files: m.Files, Author: m.Author, SecretHit: m.SecretHit, At: m.CreatedAt, ReadAt: m.ReadAt})
	}
	return out
}

// ---- management ----

// parseGuestTTL reads a lifetime such as "24h", "90m" or "2d"; empty is 0 (the default).
func parseGuestTTL(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return 0, guest.ErrInvalidInput
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, guest.ErrInvalidInput
	}
	return d, nil
}

type guestOpenReq struct {
	Title   string       `json:"title"`
	Project string       `json:"project"`
	Session string       `json:"session"`
	TTL     string       `json:"ttl"`
	Limits  guest.Limits `json:"limits"`
}

// handleGuestOpen is POST /v1/guest-groups. The bound session must belong to the caller, and the
// project must be inside the caller's ceiling. The invite link comes back once, with the warnings
// that apply.
func (s *Server) handleGuestOpen(c *rux.Context) {
	caller, ok := s.guestOwnerCaller(c)
	if !ok {
		return
	}
	var req guestOpenReq
	if !s.guestDecode(c, guestSmallLimit*4, &req, false) {
		return
	}
	req.Session = strings.TrimSpace(req.Session)
	project := strings.TrimSpace(req.Project)
	// A project named in the body is judged against the ceiling before anything else is looked at,
	// so a caller cannot tell sessions of projects it may not see from missing ones.
	if project != "" && !s.requireProjectScope(c, project) {
		return
	}
	if req.Session == "" || s.relay == nil {
		s.writeGuestError(c, guest.ErrInvalidInput)
		return
	}
	a, err := s.relay.Session(req.Session)
	if err != nil || a.CallerID != caller {
		// An unknown session and someone else's look the same.
		s.writeGuestError(c, guest.ErrForbidden)
		return
	}
	if project == "" {
		project = a.ProjectKey
		if !s.requireProjectScope(c, project) {
			return
		}
	}
	ttl, err := parseGuestTTL(req.TTL)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	g, invite, err := s.guest.Open(c.Req.Context(), guest.OpenInput{Owner: caller, Project: project, SessionID: req.Session,
		Title: req.Title, TTL: ttl, Limits: req.Limits})
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	base := s.guestBase(c)
	c.JSON(http.StatusCreated, map[string]any{
		"group": s.groupView(g, 0), "invite_url": base + "/g/" + g.ID + "#" + invite, "warnings": s.guestWarnings(c, caller, base),
	})
}

// guestWarnings lists what the owner should know about the group just opened: an invite link that
// is not https, and an owner whose token the bound session will act with being root or holding
// execution-class permissions.
func (s *Server) guestWarnings(c *rux.Context, caller, base string) []string {
	lang := s.requestLang(c)
	out := []string{}
	if !strings.HasPrefix(strings.ToLower(base), "https://") {
		out = append(out, i18n.T(lang, "guest.warn.insecure_base", "base", base))
	}
	d := s.decisionOf(c)
	var broad []string
	if d.Root() {
		broad = append(broad, "root")
	} else {
		for _, p := range authz.Permissions() {
			if p.Risk == authz.RiskDangerous && d.Has(p.Name) {
				broad = append(broad, p.Name)
			}
		}
	}
	if len(broad) > 0 {
		out = append(out, i18n.T(lang, "guest.warn.broad_owner", "perms", strings.Join(broad, ", ")))
	}
	return out
}

type guestTTLReq struct {
	TTL string `json:"ttl"`
}

func (s *Server) handleGuestRenew(c *rux.Context) {
	g, caller, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	var req guestTTLReq
	if !s.guestDecode(c, guestSmallLimit, &req, true) {
		return
	}
	ttl, err := parseGuestTTL(req.TTL)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	g, err = s.guest.Renew(c.Req.Context(), g.ID, ttl, s.guestActor(c, caller))
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, s.groupView(g, len(s.activeMembers(c, g.ID))))
}

type guestRebindReq struct {
	Session string `json:"session"`
}

func (s *Server) handleGuestRebind(c *rux.Context) {
	g, caller, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	var req guestRebindReq
	if !s.guestDecode(c, guestSmallLimit, &req, false) {
		return
	}
	g, err := s.guest.Rebind(c.Req.Context(), g.ID, strings.TrimSpace(req.Session), s.guestActor(c, caller))
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, s.groupView(g, len(s.activeMembers(c, g.ID))))
}

func (s *Server) handleGuestResetInvite(c *rux.Context) {
	g, caller, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	invite, err := s.guest.ResetInvite(c.Req.Context(), g.ID, s.guestActor(c, caller))
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"invite_url": s.guestBase(c) + "/g/" + g.ID + "#" + invite})
}

type guestCloseReq struct {
	Reason string `json:"reason"`
}

func (s *Server) handleGuestClose(c *rux.Context) {
	g, caller, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	var req guestCloseReq
	if !s.guestDecode(c, guestSmallLimit, &req, true) {
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "closed by owner"
	}
	changed, err := s.guest.Close(c.Req.Context(), g.ID, reason, s.guestActor(c, caller))
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"closed": changed})
}

func (s *Server) handleGuestDelete(c *rux.Context) {
	g, caller, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	if err := s.guest.Delete(c.Req.Context(), g.ID, s.guestActor(c, caller)); err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleGuestKick(c *rux.Context) {
	g, caller, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	m, ok := s.guestMember(c, g, c.Param("m"))
	if !ok {
		return
	}
	if err := s.guest.Kick(c.Req.Context(), g.ID, m.ID, s.guestActor(c, caller)); err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"kicked": m.Name})
}

// ---- collaboration ----

// handleGuestList is GET /v1/guest-groups: the caller's own groups; root sees everyone's. The
// list is narrowed to the caller's ceiling.
func (s *Server) handleGuestList(c *rux.Context) {
	caller, ok := s.guestOwnerCaller(c)
	if !ok {
		return
	}
	owner := caller
	if s.callerIsRootAdmin(c) {
		owner = ""
	}
	groups, err := s.guest.ListGroups(c.Req.Context(), owner)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	groups = scopeRows(s, c, groups, func(g guest.Group) string { return g.Project })
	out := make([]guestGroupView, 0, len(groups))
	for _, g := range groups {
		out = append(out, s.groupView(g, len(s.activeMembers(c, g.ID))))
	}
	c.JSON(http.StatusOK, map[string]any{"groups": out})
}

// handleGuestShow is GET /v1/guest-groups/{id}: the group and its members with their unread counts.
func (s *Server) handleGuestShow(c *rux.Context) {
	g, _, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	all, err := s.guest.ListMembers(c.Req.Context(), g.ID)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	members := make([]guestMemberView, 0, len(all))
	active := 0
	for _, m := range all {
		if m.Status == jobstore.GuestMemberActive {
			active++
		}
		unread, _ := s.guest.List(c.Req.Context(), g, m.ID, 0, true)
		members = append(members, guestMemberView{ID: m.ID, Name: m.Name, Status: m.Status, ClientInfo: m.ClientInfo, IP: m.IP,
			JoinedAt: m.JoinedAt, LeftAt: m.LeftAt, Unread: len(unread)})
	}
	c.JSON(http.StatusOK, map[string]any{"group": s.groupView(g, active), "members": members})
}

// handleGuestOwnerMessages is GET /v1/guest-groups/{id}/messages?member=&after=&wait=&unread=1:
// the conversation of one member (id or name) or of all of them, as a long poll when wait is given.
func (s *Server) handleGuestOwnerMessages(c *rux.Context) {
	g, caller, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	q := c.Req.URL.Query()
	memberID := ""
	if ref := q.Get("member"); ref != "" {
		m, ok := s.guestMember(c, g, ref)
		if !ok {
			return
		}
		memberID = m.ID
	}
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	unread := q.Get("unread") == "1"
	wait, _ := strconv.Atoi(q.Get("wait"))
	var msgs []guest.Message
	var err error
	if wait > 0 {
		c.Set(ctxSlowExempt, true)
		msgs, err = s.guest.WaitOwner(c.Req.Context(), g, caller, memberID, after, unread, time.Duration(wait)*time.Second)
	} else {
		msgs, err = s.guest.List(c.Req.Context(), g, memberID, after, unread)
	}
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"messages": s.ownerMessages(c, g.ID, msgs)})
}

type guestReadReq struct {
	Member string `json:"member"`
	UpTo   int64  `json:"up_to"`
}

// handleGuestRead is POST /v1/guest-groups/{id}/read: marks the visitors' messages as read by the
// owner side (one member, or all when none is named).
func (s *Server) handleGuestRead(c *rux.Context) {
	g, _, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	var req guestReadReq
	if !s.guestDecode(c, guestSmallLimit, &req, true) {
		return
	}
	memberID := ""
	if req.Member != "" {
		m, ok := s.guestMember(c, g, req.Member)
		if !ok {
			return
		}
		memberID = m.ID
	}
	n, err := s.guest.MarkRead(c.Req.Context(), g, memberID, req.UpTo)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"marked": n})
}

type guestReplyReq struct {
	Member string   `json:"member"`
	Text   string   `json:"text"`
	Files  []string `json:"files"`
}

// handleGuestReply is POST /v1/guest-groups/{id}/reply: the owner side's message to one member. A
// secret in the text or a file refuses it (422 with the rule names); there is no way to force it.
func (s *Server) handleGuestReply(c *rux.Context) {
	g, caller, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	var req guestReplyReq
	if !s.guestDecode(c, guestJSONLimit, &req, false) {
		return
	}
	m, ok := s.guestMember(c, g, req.Member)
	if !ok {
		return
	}
	msg, err := s.guest.PostOut(c.Req.Context(), g, m.ID, req.Text, req.Files, s.guestActor(c, caller))
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusCreated, map[string]any{"id": msg.ID, "member": m.ID, "at": msg.CreatedAt})
}

// handleGuestOwnerUpload is POST /v1/guest-groups/{id}/files?member=&name=: a file to attach to a reply.
func (s *Server) handleGuestOwnerUpload(c *rux.Context) {
	g, _, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	m, ok := s.guestMember(c, g, c.Req.URL.Query().Get("member"))
	if !ok {
		return
	}
	c.Req.Body = http.MaxBytesReader(c.Resp, c.Req.Body, g.Limits.MaxFile+guestFileSlack)
	ref, err := s.guest.SaveOwnerFile(c.Req.Context(), g, m.ID, c.Req.URL.Query().Get("name"), c.Req.Body)
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	c.JSON(http.StatusCreated, ref)
}

// handleGuestOwnerDownload is GET /v1/guest-groups/{id}/files/{fid}: any file of the group.
func (s *Server) handleGuestOwnerDownload(c *rux.Context) {
	g, _, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	ref, rc, err := s.guest.OpenFile(c.Req.Context(), g, "", true, c.Param("fid"))
	if err != nil {
		s.writeGuestError(c, err)
		return
	}
	defer rc.Close()
	writeGuestFile(c, ref, rc)
}

type guestViewReq struct {
	Member string `json:"member"`
}

// handleGuestOwnerViewTicket is POST /v1/guest-groups/{id}/view-ticket: a 60 second one-time ticket
// that opens one member's page, so the owner can see exactly what that visitor sees.
func (s *Server) handleGuestOwnerViewTicket(c *rux.Context) {
	g, _, ok := s.guestOwnerGroup(c)
	if !ok {
		return
	}
	var req guestViewReq
	if !s.guestDecode(c, guestSmallLimit, &req, false) {
		return
	}
	m, ok := s.guestMember(c, g, req.Member)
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

// guestPartyLabel is the mail view's label of a guest sender id ("<group>/<member>"): 「访客 <名字>
// （<组标题>）」. The id alone is all the letter carries; the view layer looks the names up. "" when
// the group or member is gone (or the feature is not wired): the caller keeps the plain label.
func (s *Server) guestPartyLabel(lang i18n.Lang, id string) string {
	if s.guest == nil {
		return ""
	}
	groupID, memberID, ok := strings.Cut(id, "/")
	if !ok {
		return ""
	}
	ctx := context.Background()
	g, err := s.guest.GetGroup(ctx, groupID)
	if err != nil {
		return ""
	}
	if memberID == "" || memberID == "-" {
		return i18n.T(lang, "mail.origin.guest_group", "title", g.Title)
	}
	members, err := s.guest.ListMembers(ctx, groupID)
	if err != nil {
		return ""
	}
	for _, m := range members {
		if m.ID == memberID {
			return i18n.T(lang, "mail.origin.guest_named", "name", m.Name, "title", g.Title)
		}
	}
	return ""
}
