package notify

import "github.com/gookit/ext/imbot"

// IM bot business-error parsing (gofer-map1).
//
// Both DingTalk and Feishu answer HTTP 200 even when they REFUSE the message: the
// real outcome is a code inside the JSON response body. Treating a 2xx as
// "delivered" (the behaviour before gofer-map1) recorded a refused message as
// successful — e.g. DingTalk {errcode:310000} "keywords not in content" when the
// robot's 自定义关键词 security setting does not find the keyword.
//
// Reference for the envelopes and the codes below:
//   - DingTalk 自定义机器人 / 错误码:
//     https://open.dingtalk.com/document/orgapp/custom-robot-access
//     success {"errcode":0,"errmsg":"ok"}; an error is `errcode` + `errmsg`.
//   - Feishu 自定义机器人 / 错误码:
//     https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot
//     success {"code":0,"msg":"success"} or
//     {"StatusCode":0,"StatusMessage":"success"}; an error is `code`/`msg` or
//     `StatusCode`/`StatusMessage`.
//
// Retry classification — can the SAME message succeed on a later attempt?
//   - Permanent (a retry cannot help: the payload, the secret or the token is
//     wrong, so every attempt is refused the same way): DingTalk 310000 (invalid
//     parameter: 关键词不匹配 / 签名校验失败 / 消息内容为空), 300001 (token is invalid
//     or not exist); Feishu 19001 (param invalid), 19021 (sign match fail or
//     timestamp is not within one hour from current time), 19024 (Key Words Not
//     Found).
//   - Retryable (the provider is throttling, or the cause is unknown / possibly
//     transient): DingTalk 130101 (发送速度太快而限流), Feishu 11232 (frequency
//     limited), and every code not listed above.

// ProviderError is a business rejection from an IM bot webhook: the HTTP POST
// succeeded (2xx) but the provider's own code says the message was not accepted.
// Message is the provider's original error text — it is what the delivery
// record, the log line and the console show, so the operator reads the real
// cause ("keywords not in content") instead of "status 200".
type ProviderError = imbot.ProviderError

// CheckProviderResponse inspects a webhook response body for kind and returns a
// *ProviderError when the provider accepted the HTTP call but refused the
// message. It returns nil for the generic or unknown kinds (which have no such
// envelope), for a body that is not a JSON object, and for one that carries no
// code field.
func CheckProviderResponse(kind string, body []byte) error {
	kind = imbot.NormalizeKind(kind)
	if kind != KindDingTalk && kind != KindFeishu {
		return nil
	}
	return imbot.CheckProviderResponse(kind, body)
}
