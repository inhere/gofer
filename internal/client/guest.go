package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The guest chat's owner side (design 2026-12-09-guest-chat-design.md「接口」): POST/GET
// /v1/guest-groups*. Every one of these calls is for a USER caller — the group's creator or root —
// and the server refuses a job credential with 403, a read included.
//
// The visitor side is internal/guest/guestclient and deliberately NOT here: a visitor has no gofer
// account, and the machine may hold no gofer configuration at all. That package keeps its own
// state file; this one rides the normal client credentials and session header.

// GuestGroup is one guest group as the server reports it.
type GuestGroup struct {
	ID          string      `json:"id"`
	Title       string      `json:"title"`
	Project     string      `json:"project"`
	SessionID   string      `json:"session_id"`
	Owner       string      `json:"owner"`
	Status      string      `json:"status"`
	Open        bool        `json:"open"`
	CloseReason string      `json:"close_reason,omitempty"`
	CreatedAt   int64       `json:"created_at"`
	ExpiresAt   int64       `json:"expires_at"`
	ClosedAt    int64       `json:"closed_at,omitempty"`
	Limits      GuestLimits `json:"limits"`
	Members     int         `json:"members"`
}

// GuestLimits are a group's quotas. Only the ones the CLI reports are carried.
type GuestLimits struct {
	MaxMembers       int   `json:"max_members"`
	PerMinute        int   `json:"per_minute"`
	MaxBody          int   `json:"max_body"`
	MaxMsgsPerMember int   `json:"max_msgs_member"`
	MaxFile          int64 `json:"max_file"`
	MaxFilesPerGroup int64 `json:"max_files_group"`
}

// GuestMember is one visitor of a group. ID and Name are both accepted wherever a member is named.
type GuestMember struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	ClientInfo string `json:"client_info,omitempty"`
	IP         string `json:"ip,omitempty"`
	JoinedAt   int64  `json:"joined_at"`
	LeftAt     int64  `json:"left_at,omitempty"`
	Unread     int    `json:"unread"`
}

// GuestFileRef names an attachment of a message.
type GuestFileRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// GuestMessage is one entry of a visitor's conversation, as the owner sees it: Dir is "in" (the
// visitor wrote it), "out" (the owner did) or "sys" (gofer added a line). SecretHit names the rules
// an incoming message matched — only the owner side sees it.
type GuestMessage struct {
	ID         int64          `json:"id"`
	Member     string         `json:"member"`
	MemberName string         `json:"member_name,omitempty"`
	Dir        string         `json:"dir"`
	Text       string         `json:"text"`
	Files      []GuestFileRef `json:"files,omitempty"`
	Author     string         `json:"author,omitempty"`
	SecretHit  []string       `json:"secret_hit,omitempty"`
	At         int64          `json:"at"`
	ReadAt     int64          `json:"read_at,omitempty"`
}

// GuestOpenRequest is what a group is opened with. TTL is the server's spelling ("24h", "90m",
// "2d"); "" takes the server default.
type GuestOpenRequest struct {
	Title   string `json:"title,omitempty"`
	Project string `json:"project,omitempty"`
	Session string `json:"session"`
	TTL     string `json:"ttl,omitempty"`
}

// GuestRefusal is a refusal of a guest-group call: the server's status and message, and — for a
// reply the outbound secret scan stopped (422) — the names of the rules it matched, never the
// matched text.
type GuestRefusal struct {
	Status int
	Msg    string
	Detail string
	Rules  []string
}

func (e *GuestRefusal) Error() string {
	msg := e.Msg
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Detail != "" && e.Detail != msg {
		msg += ": " + e.Detail
	}
	return fmt.Sprintf("server %d: %s", e.Status, msg)
}

// GuestRefusalOf returns the refusal carried by err, or nil.
func GuestRefusalOf(err error) *GuestRefusal {
	var r *GuestRefusal
	if errors.As(err, &r) {
		return r
	}
	return nil
}

// guestCall performs one guest-group request. A non-2xx answer becomes a *GuestRefusal so the CLI
// can print the rule names of a stopped reply.
func (c *Client) guestCall(method, path string, body io.Reader, out any) error {
	resp, err := c.do(method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		var se struct {
			Error  string   `json:"error"`
			Detail string   `json:"detail"`
			Rules  []string `json:"rules"`
		}
		_ = json.Unmarshal(data, &se)
		return &GuestRefusal{Status: resp.StatusCode, Msg: se.Error, Detail: se.Detail, Rules: se.Rules}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// guestJSON encodes a request body the way guestCall sends it.
func guestJSON(v any) (io.Reader, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(raw), nil
}

func guestPath(id string, rest ...string) string {
	p := "/v1/guest-groups"
	if id != "" {
		p += "/" + url.PathEscape(id)
	}
	for _, seg := range rest {
		p += "/" + seg
	}
	return p
}

// OpenGuestGroup creates a group bound to one of the caller's sessions. The invite link comes back
// once, with the warnings that apply (a non-https base address, an owner whose token can do more
// than messaging).
func (c *Client) OpenGuestGroup(req GuestOpenRequest) (GuestGroup, string, []string, error) {
	body, err := guestJSON(req)
	if err != nil {
		return GuestGroup{}, "", nil, fmt.Errorf("encode guest open request: %w", err)
	}
	var out struct {
		Group     GuestGroup `json:"group"`
		InviteURL string     `json:"invite_url"`
		Warnings  []string   `json:"warnings"`
	}
	if err := c.guestCall(http.MethodPost, guestPath(""), body, &out); err != nil {
		return GuestGroup{}, "", nil, err
	}
	return out.Group, out.InviteURL, out.Warnings, nil
}

// ListGuestGroups lists the groups this caller owns (root: every group).
func (c *Client) ListGuestGroups() ([]GuestGroup, error) {
	var out struct {
		Groups []GuestGroup `json:"groups"`
	}
	err := c.guestCall(http.MethodGet, guestPath(""), nil, &out)
	return out.Groups, err
}

// GetGuestGroup reads one group with its members.
func (c *Client) GetGuestGroup(id string) (GuestGroup, []GuestMember, error) {
	var out struct {
		Group   GuestGroup    `json:"group"`
		Members []GuestMember `json:"members"`
	}
	err := c.guestCall(http.MethodGet, guestPath(id), nil, &out)
	return out.Group, out.Members, err
}

// GuestMessages reads a conversation: one member (id or name; "" = every member) after message id
// after. wait > 0 holds the request as a long poll; unread only asks for the visitor's messages the
// owner side has not read yet.
func (c *Client) GuestMessages(id, member string, after int64, wait time.Duration, unread bool) ([]GuestMessage, error) {
	q := url.Values{}
	if member != "" {
		q.Set("member", member)
	}
	if after > 0 {
		q.Set("after", strconv.FormatInt(after, 10))
	}
	if secs := int(wait / time.Second); secs > 0 {
		q.Set("wait", strconv.Itoa(secs))
	}
	if unread {
		q.Set("unread", "1")
	}
	path := guestPath(id, "messages")
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out struct {
		Messages []GuestMessage `json:"messages"`
	}
	err := c.guestCall(http.MethodGet, path, nil, &out)
	return out.Messages, err
}

// MarkGuestRead marks the visitors' messages as read by the owner side (one member, or all when
// member is ""). upTo 0 marks everything the server has.
func (c *Client) MarkGuestRead(id, member string, upTo int64) (int, error) {
	body, err := guestJSON(map[string]any{"member": member, "up_to": upTo})
	if err != nil {
		return 0, fmt.Errorf("encode guest read request: %w", err)
	}
	var out struct {
		Marked int `json:"marked"`
	}
	if err := c.guestCall(http.MethodPost, guestPath(id, "read"), body, &out); err != nil {
		return 0, err
	}
	return out.Marked, nil
}

// UploadGuestFile stages a text attachment for a reply to one member; the returned id goes into
// ReplyGuest's files.
func (c *Client) UploadGuestFile(id, member, name string, r io.Reader) (GuestFileRef, error) {
	q := url.Values{}
	q.Set("member", member)
	q.Set("name", name)
	var out GuestFileRef
	err := c.guestCall(http.MethodPost, guestPath(id, "files")+"?"+q.Encode(), r, &out)
	return out, err
}

// DownloadGuestFile reads one file of the group. The caller closes the returned reader.
func (c *Client) DownloadGuestFile(id, fid string) (io.ReadCloser, string, error) {
	resp, err := c.do(http.MethodGet, guestPath(id, "files", url.PathEscape(fid)), nil)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		var se struct {
			Error  string   `json:"error"`
			Detail string   `json:"detail"`
			Rules  []string `json:"rules"`
		}
		_ = json.Unmarshal(data, &se)
		return nil, "", &GuestRefusal{Status: resp.StatusCode, Msg: se.Error, Detail: se.Detail, Rules: se.Rules}
	}
	name := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		name = params["filename"]
	}
	return resp.Body, name, nil
}

// ReplyGuest writes the owner side's message to one member. A secret in the text or a file refuses
// it (a *GuestRefusal with 422 and the rule names); there is no way to force it.
func (c *Client) ReplyGuest(id, member, text string, files []string) (int64, error) {
	if files == nil {
		files = []string{}
	}
	body, err := guestJSON(map[string]any{"member": member, "text": text, "files": files})
	if err != nil {
		return 0, fmt.Errorf("encode guest reply: %w", err)
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := c.guestCall(http.MethodPost, guestPath(id, "reply"), body, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// RenewGuest sets the group's expiry to now + ttl; ttl "" takes the server default.
func (c *Client) RenewGuest(id, ttl string) (GuestGroup, error) {
	body, err := guestJSON(map[string]any{"ttl": ttl})
	if err != nil {
		return GuestGroup{}, fmt.Errorf("encode guest renew request: %w", err)
	}
	var g GuestGroup
	err = c.guestCall(http.MethodPost, guestPath(id, "renew"), body, &g)
	return g, err
}

// RebindGuest moves the group onto another session of the caller.
func (c *Client) RebindGuest(id, session string) (GuestGroup, error) {
	body, err := guestJSON(map[string]any{"session": session})
	if err != nil {
		return GuestGroup{}, fmt.Errorf("encode guest rebind request: %w", err)
	}
	var g GuestGroup
	err = c.guestCall(http.MethodPost, guestPath(id, "rebind"), body, &g)
	return g, err
}

// ResetGuestInvite replaces the invite token: the old link stops working, the joined visitors keep
// theirs. The new link is shown once.
func (c *Client) ResetGuestInvite(id string) (string, error) {
	var out struct {
		InviteURL string `json:"invite_url"`
	}
	if err := c.guestCall(http.MethodPost, guestPath(id, "reset-invite"), nil, &out); err != nil {
		return "", err
	}
	return out.InviteURL, nil
}

// CloseGuest ends the group now; reason is the line its visitors see.
func (c *Client) CloseGuest(id, reason string) (bool, error) {
	body, err := guestJSON(map[string]any{"reason": reason})
	if err != nil {
		return false, fmt.Errorf("encode guest close request: %w", err)
	}
	var out struct {
		Closed bool `json:"closed"`
	}
	if err := c.guestCall(http.MethodPost, guestPath(id, "close"), body, &out); err != nil {
		return false, err
	}
	return out.Closed, nil
}

// DeleteGuest removes the group with its members, conversation and attachments.
func (c *Client) DeleteGuest(id string) error {
	return c.guestCall(http.MethodDelete, guestPath(id), nil, nil)
}

// KickGuestMember removes one visitor (id or name); the answer is the name it had.
func (c *Client) KickGuestMember(id, member string) (string, error) {
	var out struct {
		Kicked string `json:"kicked"`
	}
	path := guestPath(id, "members", url.PathEscape(member), "kick")
	if err := c.guestCall(http.MethodPost, path, nil, &out); err != nil {
		return "", err
	}
	return out.Kicked, nil
}

// GuestRef splits "<group>[/<member>]" into its two parts.
func GuestRef(ref string) (group, member string) {
	group, member, _ = strings.Cut(strings.TrimSpace(ref), "/")
	return strings.TrimSpace(group), strings.TrimSpace(member)
}
