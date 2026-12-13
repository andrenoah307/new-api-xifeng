package controller

import (
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
)

func TestAstra63ChannelTestRequest(t *testing.T) {
	req, ok := buildTestRequest("gpt-6.3-astra", "", &model.Channel{Type: constant.ChannelTypeOpenAI}, false).(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	require.Nil(t, req.MaxTokens)
	require.NotNil(t, req.MaxCompletionTokens)
	require.Equal(t, uint(16), *req.MaxCompletionTokens)
}
