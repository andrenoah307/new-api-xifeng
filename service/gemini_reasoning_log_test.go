package service

import (
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service/relayconvert"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiRequestThinkingLevelReachesUsageLog(t *testing.T) {
	for _, tc := range []struct {
		name, body, effort string
		budget             *int
	}{
		{"camel case", `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"}}}`, "high", nil},
		{"snake case enum", `{"generationConfig":{"thinking_config":{"thinking_level":" MEDIUM "}}}`, "medium", nil},
		{"unknown preserved", `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"ULTRA"}}}`, "ULTRA", nil},
		{"explicit zero", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`, "", common.GetPointer(0)},
		{"dynamic budget", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":-1}}}`, "", common.GetPointer(-1)},
		{"positive budget", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":8192}}}`, "", common.GetPointer(8192)},
		{"unspecified", `{}`, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var req dto.GeminiChatRequest
			require.NoError(t, common.UnmarshalJsonStr(tc.body, &req))
			before, err := common.Marshal(req)
			require.NoError(t, err)
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1beta/models/gemini-test:generateContent", nil)
			info := relaycommon.GenRelayInfoGemini(ctx, &req)
			info.ChannelMeta = &relaycommon.ChannelMeta{}
			other := GenerateTextOtherInfo(ctx, info, 1, 1, 1, 0, 0, 0, 0)
			if tc.effort == "" {
				assert.NotContains(t, other, "reasoning_effort")
			} else {
				assert.Equal(t, tc.effort, other["reasoning_effort"])
			}
			if tc.budget == nil {
				assert.NotContains(t, other, "thinking_budget")
			} else {
				assert.Equal(t, *tc.budget, other["thinking_budget"])
			}
			assert.NotContains(t, other, "thinking_type")
			after, err := common.Marshal(req)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), "logging must preserve the upstream request")
		})
	}
}

func TestGeminiExtraBodyThinkingLevelReachesUsageLog(t *testing.T) {
	req := &dto.GeneralOpenAIRequest{Model: "gemini-test", ExtraBody: []byte(`{"google":{"thinking_config":{"thinking_level":" LOW "}}}`)}
	info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAI, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gemini-test"}}
	result, err := relayconvert.ConvertRequest(nil, info, types.RelayFormatGemini, req)
	require.NoError(t, err)
	converted, ok := result.Value.(*dto.GeminiChatRequest)
	require.True(t, ok)
	assert.Equal(t, " LOW ", converted.GenerationConfig.ThinkingConfig.ThinkingLevel)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	other := GenerateTextOtherInfo(ctx, info, 1, 1, 1, 0, 0, 0, 0)
	assert.Equal(t, "low", other["reasoning_effort"])
	assert.NotContains(t, other, "thinking_type")
}
