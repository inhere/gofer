// Package guestclient is the visitor side of the guest chat (design 2026-12-09-guest-chat-design.md):
// what `gofer guest join|send|wait|ls|get|leave|view` is made of. It talks to a server's /g/* routes
// with the invite or member token in the Authorization header and keeps one small state file per
// group. It never reads gofer's own configuration: a visitor has no gofer account, and the machine
// may not even have a config.
//
// The package sits below the entry layers (G021/G022): it imports no httpapi / commands / core.
package guestclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// Message is one entry of the visitor's conversation. Dir is "in" for what this visitor sent, "out"
// for what the owner side wrote, "sys" for a line gofer added (a renewal).
type Message struct {
	ID    int64     `json:"id"`
	Dir   string    `json:"dir"`
	Text  string    `json:"text"`
	Files []FileRef `json:"files,omitempty"`
	At    int64     `json:"at"`
}

// FromOwner reports whether the message came from the other side (or from the system) rather than
// from this visitor: those are the ones a waiting visitor wants to hear about.
func (m Message) FromOwner() bool { return m.Dir != "in" }

// FileRef names an attachment of a message.
type FileRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Options configure a Client. The zero value works: state under the user's config directory, the
// default HTTP client, the link's own address.
type Options struct {
	// Dir holds the state files. Empty = <user config dir>/gofer-guest.
	Dir string
	// HTTP is the client every request goes through. Nil = a client with no overall timeout (a long
	// poll holds a request for up to a minute; contexts bound every call instead).
	HTTP *http.Client
	// Remote replaces the base address of the link for every call (the link was made for another
	// network, or a tunnel is in the way). Empty = use the link's address. "host" or "host:<port>"
	// finds this container's host by probing (see resolveHostRemote), for `gofer tool proxy`.
	Remote string
}

// Client opens, finds and talks to the visitor's guest groups.
type Client struct {
	dir    string
	http   *http.Client
	remote string
}

// New builds a Client.
func New(opt Options) *Client {
	c := &Client{dir: opt.Dir, http: opt.HTTP, remote: strings.TrimRight(strings.TrimSpace(opt.Remote), "/")}
	if c.http == nil {
		c.http = &http.Client{}
	}
	return c
}

// Errors a caller can test with errors.Is. They match an *APIError by its status.
var (
	// ErrUnauthorized: the token is wrong, or belongs to another group (401).
	ErrUnauthorized = errors.New("guest: unauthorized")
	// ErrGone: the group ended, or this visitor left or was removed (410).
	ErrGone = errors.New("guest: the group has ended or you are no longer a member")
	// ErrQuota: a size or count quota was exceeded (413).
	ErrQuota = errors.New("guest: quota exceeded")
	// ErrRateLimited: too many requests or connections (429).
	ErrRateLimited = errors.New("guest: rate limited")
	// ErrSessionEnded: the owner's session has ended and cannot take the message (409).
	ErrSessionEnded = errors.New("guest: the owner's session has ended")
	// ErrNoState: no joined group is known on this machine.
	ErrNoState = errors.New("guest: no joined group on this machine (run: gofer guest join <link>)")
	// ErrAmbiguous: several joined groups are known and none was named.
	ErrAmbiguous = errors.New("guest: several joined groups; name one with --group")
)

// APIError is a refusal from the server: its status and the message it gave.
type APIError struct {
	Status int
	Msg    string
	Detail string
	Rules  []string
}

func (e *APIError) Error() string {
	msg := e.Msg
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Detail != "" && e.Detail != msg {
		msg += " (" + e.Detail + ")"
	}
	return fmt.Sprintf("guest server answered %d: %s", e.Status, msg)
}

// Is makes errors.Is(err, ErrGone) and the like work on the status.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Status == http.StatusUnauthorized
	case ErrGone:
		return e.Status == http.StatusGone
	case ErrQuota:
		return e.Status == http.StatusRequestEntityTooLarge
	case ErrRateLimited:
		return e.Status == http.StatusTooManyRequests
	case ErrSessionEnded:
		return e.Status == http.StatusConflict
	}
	return false
}

// Link is an invite link taken apart.
type Link struct {
	// Base is the server's address with any path prefix, no trailing slash ("https://host:8080").
	Base string
	// Group is the group id.
	Group string
	// Token is the invite token: the part of the link after '#'.
	Token string
}

// ParseLink reads an invite link of the form <base>/g/<group>#<token>.
func ParseLink(raw string) (Link, error) {
	// Quotes and angle brackets around a pasted link are not part of it: cmd.exe passes
	// 'single quotes' through literally, and chat clients wrap links in <...>.
	u, err := url.Parse(strings.Trim(strings.TrimSpace(raw), `'"<> `))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Link{}, errors.New("guest: the link must be an http(s) URL like https://host:8080/g/<group>#<token>")
	}
	i := strings.LastIndex(u.Path, "/g/")
	if i < 0 {
		return Link{}, errors.New("guest: the link has no /g/<group> path")
	}
	group := strings.Trim(u.Path[i+len("/g/"):], "/")
	if !validGroupID(group) {
		return Link{}, errors.New("guest: the link's group id is malformed")
	}
	if u.Fragment == "" {
		return Link{}, errors.New("guest: the link has no token (the part after '#'); ask for the full invite link")
	}
	base := url.URL{Scheme: u.Scheme, Host: u.Host, Path: strings.TrimRight(u.Path[:i], "/")}
	return Link{Base: base.String(), Group: group, Token: u.Fragment}, nil
}

// validGroupID accepts what a group id is made of; it is also a file name, so nothing else passes.
func validGroupID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// State is what the visitor keeps of one joined group (one file, 0600).
type State struct {
	// Server is the base address the calls go to (the link's, or --remote).
	Server string `json:"server"`
	Group  string `json:"group"`
	Title  string `json:"title,omitempty"`
	// Name is the visitor's final name in the group; Member its id.
	Name   string `json:"name"`
	Member string `json:"member,omitempty"`
	// Token is the member token. It never leaves this file except in the Authorization header.
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
	// LastRead is the id of the last message `wait` handed over.
	LastRead int64 `json:"last_read"`
}

// Join trades the invite token of the link for a member token and remembers the group. name is the
// visitor's name (the server may add a suffix when it is taken).
func (c *Client) Join(ctx context.Context, rawLink, name string) (State, error) {
	link, err := ParseLink(rawLink)
	if err != nil {
		return State{}, err
	}
	base := link.Base
	if c.remote != "" {
		// "host[:port]" means the proxy on this container's host: find its address once, here,
		// and keep the address that answered (the state records it for every later call).
		if base, err = c.resolveHostRemote(ctx, c.remote); err != nil {
			return State{}, err
		}
	}
	var out struct {
		Group     string `json:"group"`
		Title     string `json:"title"`
		ExpiresAt int64  `json:"expires_at"`
		Member    string `json:"member"`
		Name      string `json:"name"`
		Token     string `json:"token"`
	}
	if err := c.call(ctx, http.MethodPost, base+"/g/"+link.Group+"/join", link.Token,
		map[string]string{"name": name, "client": clientInfo()}, &out); err != nil {
		return State{}, err
	}
	st := State{Server: base, Group: link.Group, Title: out.Title, Name: out.Name, Member: out.Member, Token: out.Token, ExpiresAt: out.ExpiresAt}
	if out.Token == "" {
		return State{}, errors.New("guest: the server did not return a member token")
	}
	if err := c.save(st); err != nil {
		return State{}, err
	}
	return st, nil
}

func clientInfo() string { return "gofer guest" }

// call sends one JSON request and decodes a JSON answer into out (nil = discard). A non-2xx answer
// is an *APIError.
func (c *Client) call(ctx context.Context, method, target, token string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.do(req, token, out)
}

func (c *Client) do(req *http.Request, token string, out any) error {
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return redactURLError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return apiError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// redactURLError drops the URL from a transport error: it names the server, which is fine, but a
// caller printing the error should never be one step from a token-carrying URL.
func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("guest: %s %s: %w", ue.Op, ue.URL, ue.Err)
	}
	return err
}

func apiError(resp *http.Response) error {
	var body struct {
		Error  string   `json:"error"`
		Detail string   `json:"detail"`
		Rules  []string `json:"rules"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	_ = json.Unmarshal(raw, &body)
	return &APIError{Status: resp.StatusCode, Msg: body.Error, Detail: body.Detail, Rules: body.Rules}
}

// Session is one joined group, ready to talk. Methods are for one goroutine at a time.
type Session struct {
	c  *Client
	st State
}

// Open finds the joined group named group, or the only one when group is "".
func (c *Client) Open(group string) (*Session, error) {
	st, err := c.Pick(group)
	if err != nil {
		return nil, err
	}
	return &Session{c: c, st: st}, nil
}

// State is a copy of the session's state.
func (s *Session) State() State { return s.st }

func (s *Session) url(path string) string { return s.st.Server + "/g/" + s.st.Group + path }

// Send posts a message. files are local paths, uploaded first and attached by id.
func (s *Session) Send(ctx context.Context, text string, files []string) (int64, error) {
	ids := make([]string, 0, len(files))
	for _, p := range files {
		id, err := s.upload(ctx, p)
		if err != nil {
			return 0, err
		}
		ids = append(ids, id)
	}
	var out struct {
		ID int64 `json:"id"`
	}
	err := s.c.call(ctx, http.MethodPost, s.url("/messages"), s.st.Token, map[string]any{"text": text, "files": ids}, &out)
	return out.ID, err
}

func (s *Session) upload(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url("/files?name="+url.QueryEscape(filepath.Base(path))), f)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	var out FileRef
	if err := s.c.do(req, s.st.Token, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// List returns the conversation after message id `after` (0 = from the start). It changes nothing
// locally.
func (s *Session) List(ctx context.Context, after int64) ([]Message, error) {
	return s.fetch(ctx, after, 0)
}

func (s *Session) fetch(ctx context.Context, after int64, wait time.Duration) ([]Message, error) {
	q := "?after=" + strconv.FormatInt(after, 10)
	if wait > 0 {
		q += "&wait=" + strconv.Itoa(int(wait/time.Second))
	}
	var out struct {
		Messages []Message `json:"messages"`
	}
	if err := s.c.call(ctx, http.MethodGet, s.url("/messages"+q), s.st.Token, nil, &out); err != nil {
		return nil, err
	}
	return out.Messages, nil
}

// maxPoll is the longest single long poll the server holds.
const maxPoll = 50 * time.Second

// Wait blocks until the other side writes (or the system adds a line), for at most timeout, and
// returns those messages; the visitor's own messages are skipped. It reads over a websocket and
// falls back to the long poll when the socket cannot be had. timeout <= 0 looks once without
// waiting. The read position advances and is saved, so the next Wait returns only what is new. An
// empty result with a nil error is the timeout.
func (s *Session) Wait(ctx context.Context, timeout time.Duration) ([]Message, error) {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	wctx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		wctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	if timeout > 0 {
		msgs, err := s.waitSocket(wctx)
		switch {
		case err == nil:
			if ctx.Err() != nil {
				return s.finishWait(ctx, nil, ctx.Err())
			}
			return s.finishWait(ctx, msgs, nil)
		case !errors.Is(err, errNoSocket):
			return s.finishWait(ctx, nil, err)
		}
	}
	for {
		poll := time.Duration(0)
		if timeout > 0 {
			poll = time.Until(deadline)
			if poll <= 0 {
				return s.finishWait(ctx, nil, nil)
			}
			poll = min(poll, maxPoll)
			if poll < time.Second {
				poll = time.Second
			}
		}
		batch, err := s.fetch(wctx, s.st.LastRead, poll)
		if err != nil {
			return s.finishWait(ctx, nil, err)
		}
		if len(batch) > 0 {
			s.st.LastRead = batch[len(batch)-1].ID
		}
		if got := fromOwner(batch); len(got) > 0 {
			return s.finishWait(ctx, got, nil)
		}
		if timeout <= 0 {
			return s.finishWait(ctx, nil, nil)
		}
	}
}

// errNoSocket reports that the websocket could not be used and the long poll should take over.
var errNoSocket = errors.New("guest: no websocket")

func (s *Session) waitSocket(ctx context.Context) ([]Message, error) {
	wsURL := "ws" + strings.TrimPrefix(s.url("/ws?after="+strconv.FormatInt(s.st.LastRead, 10)), "http")
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient: s.c.http, HTTPHeader: http.Header{"Authorization": []string{"Bearer " + s.st.Token}}})
	if err != nil {
		if resp != nil {
			switch resp.StatusCode {
			case http.StatusUnauthorized, http.StatusGone:
				return nil, &APIError{Status: resp.StatusCode}
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errNoSocket
	}
	defer conn.CloseNow()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == 4410 {
				return nil, &APIError{Status: http.StatusGone}
			}
			if ctx.Err() != nil {
				return nil, nil // the deadline: a timeout, not a failure
			}
			return nil, errNoSocket
		}
		var frame struct {
			Messages []Message `json:"messages"`
		}
		if json.Unmarshal(data, &frame) != nil || len(frame.Messages) == 0 {
			continue
		}
		s.st.LastRead = frame.Messages[len(frame.Messages)-1].ID
		if got := fromOwner(frame.Messages); len(got) > 0 {
			return got, nil
		}
	}
}

func fromOwner(msgs []Message) []Message {
	var out []Message
	for _, m := range msgs {
		if m.FromOwner() {
			out = append(out, m)
		}
	}
	return out
}

// finishWait saves the read position (whatever the outcome moved it) and returns the result. A
// deadline of Wait itself is a timeout (nil, nil), a cancelled parent context is its error.
func (s *Session) finishWait(parent context.Context, msgs []Message, err error) ([]Message, error) {
	if saveErr := s.c.save(s.st); saveErr != nil && err == nil {
		err = saveErr
	}
	if err != nil && errors.Is(err, context.DeadlineExceeded) && parent.Err() == nil {
		err = nil
	}
	return msgs, err
}

// Get downloads an attachment into w and returns its name.
func (s *Session) Get(ctx context.Context, fileID string, w io.Writer) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url("/files/"+url.PathEscape(fileID)), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+s.st.Token)
	resp, err := s.c.http.Do(req)
	if err != nil {
		return "", redactURLError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", apiError(resp)
	}
	name := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		name = params["filename"]
	}
	if _, err := io.Copy(w, resp.Body); err != nil {
		return name, err
	}
	return name, nil
}

// Leave tells the server this visitor is done and forgets the group locally. The local state goes
// even when the server cannot be reached (the error says so).
func (s *Session) Leave(ctx context.Context) error {
	err := s.c.call(ctx, http.MethodPost, s.url("/leave"), s.st.Token, nil, nil)
	if err != nil && !errors.Is(err, ErrGone) && !errors.Is(err, ErrUnauthorized) {
		return err
	}
	return s.c.forget(s.st.Group)
}

// ViewURL trades the member token for a 60 second, one-time ticket and returns the page address
// that takes it: <base>/g/<group>#<ticket>. The member token itself never enters a URL.
func (s *Session) ViewURL(ctx context.Context) (string, error) {
	var out struct {
		Ticket string `json:"ticket"`
	}
	if err := s.c.call(ctx, http.MethodPost, s.url("/view-ticket"), s.st.Token, nil, &out); err != nil {
		return "", err
	}
	if out.Ticket == "" {
		return "", errors.New("guest: the server did not return a ticket")
	}
	return s.url("") + "#" + out.Ticket, nil
}
