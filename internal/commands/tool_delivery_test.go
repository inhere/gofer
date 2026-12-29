package commands

import (
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"
)

const sampleDeliveryJSON = `{"id":42,"event_type":"session.awaiting_reply","target":"hook:weixin-bridge","status":"pending","attempts":2,"next_retry_at":1735490120,"last_error":"exit status 1","created_at":1735489000,"updated_at":1735489120}`

func TestToolDeliveryRealDispatch(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	stub := newTriggerStub(t, map[string]string{
		"GET /v1/notify/deliveries/42": sampleDeliveryJSON,
	})
	app := NewApp("test")
	var code int
	out := captureOutput(t, func() {
		code = app.Run([]string{"tool", "delivery", "42"})
	})
	assert.Eq(t, 0, code)
	for _, want := range []string{"42", "pending", "session.awaiting_reply", "hook:weixin-bridge", "2", "2024-12-29T16:35:20Z", "exit status 1"} {
		assert.True(t, strings.Contains(out, want))
	}
	assert.False(t, han.MatchString(out))
	req := stub.last(t)
	assert.Eq(t, "GET", req.Method)
	assert.Eq(t, "/v1/notify/deliveries/42", req.Path)
}

func TestToolDeliveryJSONAndInvalidID(t *testing.T) {
	t.Setenv("GOFER_LANG", "zh-CN")
	newTriggerStub(t, map[string]string{
		"GET /v1/notify/deliveries/42": sampleDeliveryJSON,
	})
	t.Cleanup(func() { toolDeliveryOpts.jsonOut = false })

	app := NewApp("test")
	var code int
	out := captureOutput(t, func() {
		code = app.Run([]string{"tool", "delivery", "42", "--json"})
	})
	assert.Eq(t, 0, code)
	assert.True(t, strings.Contains(out, `"status": "pending"`))
	assert.True(t, strings.Contains(out, `"attempts": 2`))
	assert.True(t, strings.Contains(out, `"next_retry_at": 1735490120`))

	toolDeliveryOpts.jsonOut = false
	badCode := NewApp("test").Run([]string{"tool", "delivery", "not-a-number"})
	assert.Neq(t, 0, badCode)
}
