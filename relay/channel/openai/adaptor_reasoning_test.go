package openai

import (
	"testing"

	"github.com/QuantumNous/new-api/dto"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/require"
)

func TestConvertOpenAIRequestRecordsReasoningEffortForNonGPT5Model(t *testing.T) {
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "grok-4.6"}}
	request := &dto.GeneralOpenAIRequest{
		Model:           "grok-4.6",
		ReasoningEffort: "high",
	}

	_, err := (&Adaptor{}).ConvertOpenAIRequest(nil, info, request)
	require.NoError(t, err)
	require.Equal(t, "high", info.ReasoningEffort)
}

func TestAstra63ChatCompatibility(t *testing.T) {
	for _, name := range []string{"gpt-6.3-astra", "gpt-6.3-astra-2026-12-11", "gpt-6.3-astra-custom"} {
		t.Run(name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: name}}
			limit, temp, probs, top := uint(42), 0.5, true, 2
			req := &dto.GeneralOpenAIRequest{Model: name, MaxTokens: &limit, Temperature: &temp, TopP: &temp, LogProbs: &probs, TopLogProbs: &top, Messages: []dto.Message{{Role: "system"}}}
			_, err := (&Adaptor{}).ConvertOpenAIRequest(nil, info, req)
			require.NoError(t, err)
			if name == "gpt-6.3-astra-custom" {
				require.Equal(t, "system", req.Messages[0].Role)
				require.Equal(t, &limit, req.MaxTokens)
				require.Equal(t, &temp, req.Temperature)
				return
			}
			require.Equal(t, "developer", req.Messages[0].Role)
			require.Equal(t, &limit, req.MaxCompletionTokens)
			require.Nil(t, req.MaxTokens)
			require.Nil(t, req.Temperature)
			require.Nil(t, req.TopP)
			require.Nil(t, req.LogProbs)
			require.Nil(t, req.TopLogProbs)
		})
	}
}
