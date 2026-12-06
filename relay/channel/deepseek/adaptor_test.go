package deepseek

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	appconstant "github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeResponsesRouting(t *testing.T) {
	for _, tt := range []struct {
		name   string
		format types.RelayFormat
		mode   int
		path   string
	}{
		{"responses", types.RelayFormatOpenAIResponses, constant.RelayModeResponses, "/responses"},
		{"messages", types.RelayFormatClaude, constant.RelayModeChatCompletions, "/anthropic/v1/messages"},
		{"chat", types.RelayFormatOpenAI, constant.RelayModeChatCompletions, "/v1/chat/completions"},
		{"fim", types.RelayFormatOpenAI, constant.RelayModeCompletions, "/beta/completions"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: "https://api.deepseek.com"}, RelayFormat: tt.format, RelayMode: tt.mode}
			got, err := (&Adaptor{}).GetRequestURL(info)
			require.NoError(t, err)
			assert.Equal(t, "https://api.deepseek.com"+tt.path, got)
		})
	}
}

func TestNativeResponsesConversion(t *testing.T) {
	for _, tt := range []struct{ name, model, mapped, effort, wantModel, wantEffort string }{
		{"plain", "deepseek-flash", "", "high", "deepseek-flash", "high"},
		{"max", "deepseek-v4-pro-max", "", "low", "deepseek-v4-pro", "max"},
		{"off", "deepseek-v4-pro-none", "", "high", "deepseek-v4-pro", "none"},
		{"mapped", "alias", "deepseek-v4-pro-max", "low", "deepseek-v4-pro", "max"},
		{"unrecognized suffix", "deepseek-flash-max", "", "high", "deepseek-flash-max", "high"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var req dto.OpenAIResponsesRequest
			require.NoError(t, common.Unmarshal([]byte(`{"input":"hello","temperature":0,"parallel_tool_calls":false,"max_output_tokens":64,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}`), &req))
			req.Model = tt.model
			req.Reasoning = &dto.Reasoning{Effort: tt.effort}
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: tt.mapped}}
			converted, err := (&Adaptor{}).ConvertOpenAIResponsesRequest(nil, info, req)
			require.NoError(t, err)
			out := converted.(dto.OpenAIResponsesRequest)
			assert.Equal(t, tt.wantModel, out.Model)
			require.NotNil(t, out.Reasoning)
			assert.Equal(t, tt.wantEffort, out.Reasoning.Effort)
			assert.Equal(t, tt.wantEffort, info.ReasoningEffort)
			assert.Equal(t, tt.effort, req.Reasoning.Effort, "retry input must remain unchanged")
			encoded, err := common.Marshal(out)
			require.NoError(t, err)
			assert.Contains(t, string(encoded), `"temperature":0`)
			assert.Contains(t, string(encoded), `"parallel_tool_calls":false`)
			assert.Equal(t, req.Input, out.Input)
			assert.Equal(t, req.Tools, out.Tools)
		})
	}
}

func TestNativeResponsesUsage(t *testing.T) {
	oldTimeout := appconstant.StreamingTimeout
	appconstant.StreamingTimeout = 30
	t.Cleanup(func() { appconstant.StreamingTimeout = oldTimeout })
	for _, stream := range []bool{false, true} {
		for _, empty := range []bool{false, true} {
			name := "json"
			if stream {
				name = "sse"
			}
			if empty {
				name += "/empty"
			}
			t.Run(name, func(t *testing.T) {
				output := `[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]`
				usage := `{"input_tokens":100,"input_tokens_details":{"cached_tokens":80},"output_tokens":12,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":112}`
				if empty {
					output = "[]"
					usage = `{"input_tokens":100,"output_tokens":0,"total_tokens":100}`
				}
				body := `{"id":"resp_test","object":"response","status":"completed","output":` + output + `,"usage":` + usage + `}`
				if stream {
					body = "data: {\"type\":\"response.completed\",\"response\":" + body + "}\n\ndata: [DONE]\n\n"
				}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelType: appconstant.ChannelTypeDeepSeek, UpstreamModelName: "deepseek-v4-pro"}, RelayMode: constant.RelayModeResponses, RelayFormat: types.RelayFormatOpenAIResponses, IsStream: stream}
				got, apiErr := (&Adaptor{}).DoResponse(c, &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, info)
				require.Nil(t, apiErr)
				u, ok := got.(*dto.Usage)
				require.True(t, ok)
				assert.Equal(t, empty, info.ZeroChargeGuardTriggered)
				if empty {
					assert.Zero(t, u.PromptTokens)
					assert.Zero(t, u.CompletionTokens)
				} else {
					assert.Equal(t, 100, u.PromptTokens)
					assert.Equal(t, 80, u.PromptTokensDetails.CachedTokens)
					assert.Equal(t, 12, u.CompletionTokens)
				}
			})
		}
	}
}
