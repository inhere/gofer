package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"
)

func hmacB64(key []byte, data string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func TestKindHelpers(t *testing.T) {
	assert.True(t, ValidKind(""))
	assert.True(t, ValidKind("DingTalk"))
	assert.True(t, ValidKind("feishu"))
	assert.False(t, ValidKind("slack"))
	assert.Eq(t, KindGeneric, NormalizeKind(""))
	assert.Eq(t, KindDingTalk, NormalizeKind(" DingTalk "))
}

func TestRenderMessagePerKind(t *testing.T) {
	m := Message{
		EventType: "session.waiting", At: 1700000000,
		Title: "会话等待回复 · repo: 修 bug", Text: "第一步做完了\n选 A 还是 B？",
		Link: "https://gofer.example.com/sessions?sid=abc", LinkLabel: "打开会话回复",
	}

	// generic: machine contract
	b, err := RenderMessage("", m, "")
	assert.NoErr(t, err)
	var g map[string]any
	assert.NoErr(t, json.Unmarshal(b, &g))
	assert.Eq(t, m.Title, g["title"])
	assert.Eq(t, m.Link, g["link"])
	ev := g["event"].(map[string]any)
	assert.Eq(t, "session.waiting", ev["type"])

	// dingtalk: markdown with a tappable link; title repeated in the text so a
	// keyword-mode bot sees it.
	b, err = RenderMessage(KindDingTalk, m, "")
	assert.NoErr(t, err)
	var d struct {
		MsgType  string            `json:"msgtype"`
		Markdown map[string]string `json:"markdown"`
	}
	assert.NoErr(t, json.Unmarshal(b, &d))
	assert.Eq(t, "markdown", d.MsgType)
	assert.Eq(t, m.Title, d.Markdown["title"])
	assert.True(t, strings.Contains(d.Markdown["text"], m.Title))
	assert.True(t, strings.Contains(d.Markdown["text"], "选 A 还是 B？"))
	assert.True(t, strings.Contains(d.Markdown["text"], "[打开会话回复]("+m.Link+")"))

	// feishu: plain text, URL inline (the client auto-links it)
	b, err = RenderMessage(KindFeishu, m, "")
	assert.NoErr(t, err)
	var f struct {
		MsgType string            `json:"msg_type"`
		Content map[string]string `json:"content"`
	}
	assert.NoErr(t, json.Unmarshal(b, &f))
	assert.Eq(t, "text", f.MsgType)
	assert.True(t, strings.Contains(f.Content["text"], m.Title))
	assert.True(t, strings.Contains(f.Content["text"], m.Link))

	// no link → no link line, and the default label is used when one is set
	nolink := Message{Title: "t", Text: "x"}
	b, _ = RenderMessage(KindFeishu, nolink, "")
	assert.False(t, strings.Contains(string(b), "打开"))

	// long text uses the configurable default rune budget; the link carries the rest.
	long := Message{Title: "t", Text: strings.Repeat("字", 5000)}
	b, _ = RenderMessage(KindFeishu, long, "")
	assert.NoErr(t, json.Unmarshal(b, &f))
	assert.True(t, len([]rune(f.Content["text"])) > 3000)
	assert.True(t, strings.Contains(f.Content["text"], "…（已截断，完整内容见链接）"))
}

func TestNotifyMaxTextRunesConfigurable(t *testing.T) {
	m := Message{Title: "title", Text: strings.Repeat("长", 40)}
	b, err := RenderMessageWithLimit(KindFeishu, m, "", 12)
	if err != nil {
		t.Fatalf("RenderMessageWithLimit: %v", err)
	}
	text := string(b)
	if !strings.Contains(text, "…（已截断，完整内容见链接）") {
		t.Fatalf("rendered message missing truncation marker: %q", text)
	}
	if got := strings.Count(text, "长"); got != 12 {
		t.Fatalf("rendered rune count = %d, want 12: %q", got, text)
	}

	b, err = RenderMessageWithLimit(KindFeishu, m, "", 0)
	if err != nil {
		t.Fatalf("RenderMessageWithLimit default: %v", err)
	}
	if !strings.Contains(string(b), "长") {
		t.Fatal("default limit should preserve message text")
	}
}

func TestNotifyByteCapForDingTalk(t *testing.T) {
	m := Message{Title: "title", Text: strings.Repeat("界", 20000)}
	b, err := RenderMessageWithLimit(KindDingTalk, m, "", 50000)
	if err != nil {
		t.Fatalf("RenderMessageWithLimit: %v", err)
	}
	if len(b) > DingTalkFeishuMaxBytes {
		t.Fatalf("DingTalk payload bytes = %d, want <= %d", len(b), DingTalkFeishuMaxBytes)
	}
	if !strings.Contains(string(b), "…（已截断，完整内容见链接）") {
		t.Fatal("byte-capped message missing truncation marker")
	}
}

func TestApplyProviderAuth(t *testing.T) {
	now := time.Unix(1700000000, 0)
	body := []byte(`{"msg_type":"text","content":{"text":"hi"}}`)

	// no secret / generic kind → untouched (generic signs via the HMAC header)
	u, b, err := ApplyProviderAuth(KindDingTalk, "https://x/y", body, "", now)
	assert.NoErr(t, err)
	assert.Eq(t, "https://x/y", u)
	assert.Eq(t, string(body), string(b))
	u, _, err = ApplyProviderAuth(KindGeneric, "https://x/y", body, "sec", now)
	assert.NoErr(t, err)
	assert.Eq(t, "https://x/y", u)

	// dingtalk: timestamp(ms) + sign in the query, existing params kept
	u, b, err = ApplyProviderAuth(KindDingTalk, "https://oapi.dingtalk.com/robot/send?access_token=tok", body, "SECabc", now)
	assert.NoErr(t, err)
	assert.Eq(t, string(body), string(b)) // body untouched
	parsed, perr := url.Parse(u)
	assert.NoErr(t, perr)
	q := parsed.Query()
	assert.Eq(t, "tok", q.Get("access_token"))
	assert.Eq(t, "1700000000000", q.Get("timestamp"))
	want := hmacB64([]byte("SECabc"), "1700000000000\nSECabc")
	assert.Eq(t, want, q.Get("sign"))
	_, derr := base64.StdEncoding.DecodeString(q.Get("sign"))
	assert.NoErr(t, derr)

	// feishu: timestamp(sec) + sign in the body; KEY is "<ts>\n<secret>", data empty
	u, b, err = ApplyProviderAuth(KindFeishu, "https://open.feishu.cn/hook/x", body, "SECabc", now)
	assert.NoErr(t, err)
	assert.Eq(t, "https://open.feishu.cn/hook/x", u) // url untouched
	var obj map[string]any
	assert.NoErr(t, json.Unmarshal(b, &obj))
	assert.Eq(t, "1700000000", obj["timestamp"])
	assert.Eq(t, hmacB64([]byte("1700000000\nSECabc"), ""), obj["sign"])
	assert.Eq(t, "text", obj["msg_type"]) // original fields preserved

	// feishu with a non-object body is an error, not a silent bad post
	_, _, err = ApplyProviderAuth(KindFeishu, "https://x/y", []byte(`["a"]`), "s", now)
	assert.Err(t, err)
}

func TestBudgetMessage(t *testing.T) {
	msg, ok := BudgetMessage("job.budget_exceeded", `{"limit":"max_tokens","max":50000,"used":51234}`,
		JobSummary{ID: "job-1", Project: "p", Agent: "claude"}, 7)
	if !ok || msg.Title != "job budget exceeded" {
		t.Fatalf("msg = %+v ok=%v", msg, ok)
	}
	for _, want := range []string{"job job-1", "project p", "agent claude", "max_tokens 50000 (used 51234)"} {
		if !strings.Contains(msg.Text, want) {
			t.Fatalf("text %q misses %q", msg.Text, want)
		}
	}
	if _, ok := BudgetMessage("job.terminal", "", JobSummary{}, 0); ok {
		t.Fatal("another event rendered as a budget message")
	}
}

// TestSessionAwaitingReplyMessageCarriesTheRunner: the reminder line says which
// machine the session runs on (gofer-okz3 ④); "" drops the segment instead of
// leaving a dangling separator.
func TestSessionAwaitingReplyMessageCarriesTheRunner(t *testing.T) {
	msg := SessionAwaitingReplyMessage("", "job.session_awaiting_reply", "title", "", 3, "codex", "project-a", "w-lab", "", "https://x/y", 10)
	if !strings.Contains(msg.Text, "第 3 轮 · codex · project-a · runner w-lab") {
		t.Fatalf("text = %q, want the runner segment", msg.Text)
	}
	bare := SessionAwaitingReplyMessage("", "job.session_awaiting_reply", "title", "", 3, "codex", "project-a", "", "", "https://x/y", 10)
	if strings.Contains(bare.Text, "runner") {
		t.Fatalf("text = %q, an unknown runner must drop the segment", bare.Text)
	}
}
