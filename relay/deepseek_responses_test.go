package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type responsesCaptureTransport struct {
	body                []byte
	path, authorization string
}

func (r *responsesCaptureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var err error
	r.body, err = io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	r.path, r.authorization = req.URL.Path, req.Header.Get("Authorization")
	// Stop before settlement: this test verifies the actual outbound request.
	return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture rejection","type":"invalid_request_error"}}`)), Request: req}, nil
}

func TestDeepSeekResponsesFinalWireBody(t *testing.T) {
	if service.GetHttpClient() == nil {
		service.InitHttpClient()
	}
	client := service.GetHttpClient()
	oldTransport := client.Transport
	t.Cleanup(func() { client.Transport = oldTransport })
	settings := model_setting.GetGlobalSettings()
	oldPass := settings.PassThroughRequestEnabled
	settings.PassThroughRequestEnabled = false
	t.Cleanup(func() { settings.PassThroughRequestEnabled = oldPass })
	const call = `[{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{}"}]`
	for _, tt := range []struct {
		name                    string
		effort                  string
		passthrough, globalPass bool
	}{
		{"override adds history", "high", false, false},
		{"override disables thinking", "none", false, false},
		{"channel passthrough", "high", true, false},
		{"global passthrough", "high", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			settings.PassThroughRequestEnabled = tt.globalPass
			capture := &responsesCaptureTransport{}
			client.Transport = capture
			body := `{"model":"alias","input":"hello","reasoning":{"effort":"none"}}`
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			t.Cleanup(func() { common.CleanupBodyStorage(c) })
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(constant.ContextKeyChannelType), constant.ChannelTypeDeepSeek)
			c.Set(string(constant.ContextKeyChannelBaseUrl), "https://api.deepseek.com")
			c.Set(string(constant.ContextKeyChannelKey), "test-key")
			c.Set(string(constant.ContextKeyOriginalModel), "alias")
			c.Set(string(constant.ContextKeyChannelSetting), dto.ChannelSettings{PassThroughBodyEnabled: tt.passthrough})
			var history any
			require.NoError(t, common.Unmarshal([]byte(call), &history))
			c.Set(string(constant.ContextKeyChannelParamOverride), map[string]interface{}{"input": history, "reasoning": map[string]interface{}{"effort": tt.effort}, "extra": map[string]interface{}{"keep": true}})
			c.Set("model_mapping", `{"alias":"deepseek-v4-pro"}`)
			var req dto.OpenAIResponsesRequest
			require.NoError(t, common.Unmarshal([]byte(body), &req))
			info := &relaycommon.RelayInfo{OriginModelName: "alias", Request: &req, RelayMode: relayconstant.RelayModeResponses, RelayFormat: types.RelayFormatOpenAIResponses}
			apiErr := ResponsesHelper(c, info)
			require.NotNil(t, apiErr)
			require.NotEmpty(t, capture.body, "must reach upstream rather than fail conversion")
			assert.Equal(t, "/responses", capture.path)
			assert.Equal(t, "Bearer test-key", capture.authorization)
			if tt.passthrough || tt.globalPass {
				assert.Equal(t, body, string(capture.body))
			} else {
				assert.Equal(t, "deepseek-v4-pro", gjson.GetBytes(capture.body, "model").String())
				assert.True(t, gjson.GetBytes(capture.body, "extra.keep").Bool())
				assert.Equal(t, tt.effort, gjson.GetBytes(capture.body, "reasoning.effort").String())
				if tt.effort == "none" {
					assert.JSONEq(t, call, gjson.GetBytes(capture.body, "input").Raw)
				} else {
					assert.Equal(t, "reasoning", gjson.GetBytes(capture.body, "input.0.type").String())
					assert.Equal(t, " ", gjson.GetBytes(capture.body, "input.0.content.0.text").String())
					assert.Equal(t, "function_call", gjson.GetBytes(capture.body, "input.1.type").String())
				}
			}
		})
	}
}
