package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
)

func expectedHmacB64(key []byte, data string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func expectedSignHex(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestImbotEquiv(t *testing.T) {
	t.Run("NormalizeKind and ValidKind", func(t *testing.T) {
		normCases := []struct {
			in   string
			want string
		}{
			{"", KindGeneric},
			{"   \t\n ", KindGeneric},
			{"generic", KindGeneric},
			{"  GENERIC  ", KindGeneric},
			{"DingTalk", KindDingTalk},
			{"  dingtalk\n", KindDingTalk},
			{"FEISHU", KindFeishu},
			{"  FeiShu ", KindFeishu},
			{"  Slack  ", "slack"},
		}
		for _, tc := range normCases {
			assert.Eq(t, tc.want, NormalizeKind(tc.in))
		}

		validCases := []struct {
			in   string
			want bool
		}{
			{"", true},
			{"   ", true},
			{"generic", true},
			{"GENERIC", true},
			{" dingtalk ", true},
			{"FeiShu", true},
			{"slack", false},
			{"  Slack ", false},
		}
		for _, tc := range validCases {
			assert.Eq(t, tc.want, ValidKind(tc.in))
		}
	})

	t.Run("Sign", func(t *testing.T) {
		body := []byte(`{"event":"job.done","ok":true}`)
		assert.Eq(t, "", Sign(body, ""))
		assert.Eq(t, expectedSignHex(body, "s3cr3t"), Sign(body, "s3cr3t"))
		// Deterministic across calls
		assert.Eq(t, Sign(body, "s3cr3t"), Sign(body, "s3cr3t"))
	})

	t.Run("ApplyProviderAuth", func(t *testing.T) {
		now := time.Unix(1700000000, 123000000)
		baseBody := []byte(`{"msg_type":"text","content":{"text":"hello"}}`)
		rawURL := "https://oapi.dingtalk.com/robot/send?access_token=tok"

		// generic returns unchanged
		gotURL, gotBody, err := ApplyProviderAuth(KindGeneric, rawURL, baseBody, "secret", now)
		assert.NoErr(t, err)
		assert.Eq(t, rawURL, gotURL)
		assert.Eq(t, string(baseBody), string(gotBody))

		// empty secret returns unchanged
		for _, kind := range []string{KindDingTalk, KindFeishu} {
			gotURL, gotBody, err = ApplyProviderAuth(kind, rawURL, baseBody, "", now)
			assert.NoErr(t, err)
			assert.Eq(t, rawURL, gotURL)
			assert.Eq(t, string(baseBody), string(gotBody))
		}

		// DingTalk adds timestamp (ms) + sign query params, preserving existing query & body
		gotURL, gotBody, err = ApplyProviderAuth(" DingTalk ", rawURL, baseBody, "dt-secret", now)
		assert.NoErr(t, err)
		assert.Eq(t, string(baseBody), string(gotBody))
		parsed, err := url.Parse(gotURL)
		assert.NoErr(t, err)
		wantTSMilli := strconv.FormatInt(now.UnixMilli(), 10)
		assert.Eq(t, "tok", parsed.Query().Get("access_token"))
		assert.Eq(t, wantTSMilli, parsed.Query().Get("timestamp"))
		assert.Eq(t, expectedHmacB64([]byte("dt-secret"), wantTSMilli+"\ndt-secret"), parsed.Query().Get("sign"))

		// Feishu adds timestamp (s) + sign fields to JSON body
		feishuURL := "https://open.feishu.cn/open-apis/bot/v2/hook/abc"
		gotURL, gotBody, err = ApplyProviderAuth(" FEISHU ", feishuURL, baseBody, "fs-secret", now)
		assert.NoErr(t, err)
		assert.Eq(t, feishuURL, gotURL)
		var obj map[string]any
		assert.NoErr(t, json.Unmarshal(gotBody, &obj))
		wantTSSec := strconv.FormatInt(now.Unix(), 10)
		assert.Eq(t, wantTSSec, obj["timestamp"])
		assert.Eq(t, expectedHmacB64([]byte(wantTSSec+"\nfs-secret"), ""), obj["sign"])
		assert.Eq(t, "text", obj["msg_type"])

		// Feishu invalid JSON and non-object JSON array must error
		_, _, err = ApplyProviderAuth(KindFeishu, feishuURL, []byte(`{bad`), "fs-secret", now)
		assert.Err(t, err)
		_, _, err = ApplyProviderAuth(KindFeishu, feishuURL, []byte(`[1,2,3]`), "fs-secret", now)
		assert.Err(t, err)
	})

	t.Run("CheckProviderResponse", func(t *testing.T) {
		okCases := []struct {
			name string
			kind string
			body string
		}{
			{"generic ignored", KindGeneric, `{"code":19024,"errcode":310000,"msg":"bad"}`},
			{"empty kind generic ignored", "", `{"code":19024,"msg":"bad"}`},
			{"unknown kind slack ignored", "slack", `{"code":19024,"msg":"bad"}`},
			{"dingtalk success zero", KindDingTalk, `{"errcode":0,"errmsg":"ok"}`},
			{"dingtalk no code field", KindDingTalk, `{"ok":true}`},
			{"feishu code zero", KindFeishu, `{"code":0,"msg":"success"}`},
			{"feishu status code zero", KindFeishu, `{"StatusCode":0,"StatusMessage":"success"}`},
			{"feishu no code field", KindFeishu, `{"ok":true}`},
			{"non json ignored", KindFeishu, `<html>ok</html>`},
		}
		for _, tc := range okCases {
			t.Run(tc.name, func(t *testing.T) {
				assert.NoErr(t, CheckProviderResponse(tc.kind, []byte(tc.body)))
			})
		}

		errCases := []struct {
			name      string
			kind      string
			body      string
			endpoint  string
			code      int64
			message   string
			permanent bool
			errText   string
		}{
			{
				name:      "dingtalk 310000 permanent",
				kind:      KindDingTalk,
				body:      `{"errcode":310000,"errmsg":"keywords not in content"}`,
				endpoint:  KindDingTalk,
				code:      310000,
				message:   "keywords not in content",
				permanent: true,
				errText:   "dingtalk rejected message: code 310000: keywords not in content (permanent)",
			},
			{
				name:      "dingtalk 300001 permanent",
				kind:      " DingTalk ",
				body:      `{"errcode":300001,"errmsg":"token is invalid"}`,
				endpoint:  KindDingTalk,
				code:      300001,
				message:   "token is invalid",
				permanent: true,
				errText:   "dingtalk rejected message: code 300001: token is invalid (permanent)",
			},
			{
				name:      "dingtalk 130101 retryable",
				kind:      KindDingTalk,
				body:      `{"errcode":130101,"errmsg":"send too fast"}`,
				endpoint:  KindDingTalk,
				code:      130101,
				message:   "send too fast",
				permanent: false,
				errText:   "dingtalk rejected message: code 130101: send too fast (retryable)",
			},
			{
				name:      "feishu code 19001 permanent",
				kind:      KindFeishu,
				body:      `{"code":19001,"msg":"param invalid"}`,
				endpoint:  KindFeishu,
				code:      19001,
				message:   "param invalid",
				permanent: true,
				errText:   "feishu rejected message: code 19001: param invalid (permanent)",
			},
			{
				name:      "feishu string code 19021 permanent",
				kind:      KindFeishu,
				body:      `{"code":"19021","msg":"sign match fail"}`,
				endpoint:  KindFeishu,
				code:      19021,
				message:   "sign match fail",
				permanent: true,
				errText:   "feishu rejected message: code 19021: sign match fail (permanent)",
			},
			{
				name:      "feishu StatusCode string 19024 permanent",
				kind:      " FEISHU ",
				body:      `{"StatusCode":"19024","StatusMessage":"Key Words Not Found"}`,
				endpoint:  KindFeishu,
				code:      19024,
				message:   "Key Words Not Found",
				permanent: true,
				errText:   "feishu rejected message: code 19024: Key Words Not Found (permanent)",
			},
			{
				name:      "feishu StatusCode 11232 retryable",
				kind:      KindFeishu,
				body:      `{"StatusCode":11232,"StatusMessage":"frequency limited"}`,
				endpoint:  KindFeishu,
				code:      11232,
				message:   "frequency limited",
				permanent: false,
				errText:   "feishu rejected message: code 11232: frequency limited (retryable)",
			},
		}
		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				err := CheckProviderResponse(tc.kind, []byte(tc.body))
				assert.Err(t, err)
				var pe *ProviderError
				assert.True(t, errors.As(err, &pe))
				assert.Eq(t, tc.endpoint, pe.Endpoint)
				assert.Eq(t, tc.code, pe.Code)
				assert.Eq(t, tc.message, pe.Message)
				assert.Eq(t, tc.permanent, pe.Permanent)
				assert.Eq(t, tc.errText, pe.Error())
			})
		}
	})

	t.Run("ValidateWebhookURL HostNotAllowedError", func(t *testing.T) {
		err := ValidateWebhookURL("https://blocked.example.test/hook", config.NotificationConfig{
			AllowHosts: []string{"allowed.example.test"},
		})
		assert.Err(t, err)
		var hostErr *HostNotAllowedError
		assert.True(t, errors.As(err, &hostErr))
		assert.Eq(t, "blocked.example.test", hostErr.Host)
	})
}
