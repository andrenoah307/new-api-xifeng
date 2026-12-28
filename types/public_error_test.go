package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublicErrorDoesNotChangeInternalDecisions(t *testing.T) {
	raw := OpenAIError{Message: "No available channel under group private-group", Type: "private-type", Code: "model_not_found", Param: "private-param", Metadata: []byte(`{"provider_name":"private-provider"}`)}
	err := WithOpenAIError(raw, 503, ErrOptionWithSkipRetry())
	before := err.Error()
	public := err.ToPublicOpenAIError("local-id")
	assert.Equal(t, "model_not_found", public.Code)
	assert.Equal(t, "", public.Param)
	assert.Empty(t, public.Metadata)
	assert.Contains(t, public.Message, "上游服务暂不可用，请稍后重试")
	assert.Contains(t, public.Message, "local-id")
	assert.NotContains(t, public.Message, "private-")
	assert.Equal(t, before, err.Error())
	assert.Equal(t, ErrorCode("model_not_found"), err.GetErrorCode())
	require.True(t, err.IsSkipRetry())
	assert.Contains(t, err.ToOpenAIError().Message, "private-group")
	assert.Equal(t, public.Message, err.ToPublicClaudeError("local-id").Message)
}

func TestPublicErrorClassifiesUpstreamInsufficientQuota(t *testing.T) {
	raw := OpenAIError{
		Message: "Forbidden: Insufficient user quota, remaining quota: $-16.580096, url: https://upstream.invalid/v1/responses",
		Type:    "upstream_error",
		Code:    "",
	}
	err := WithOpenAIError(raw, 403)
	public := err.ToPublicOpenAIError("local-id")

	assert.Equal(t, "upstream_error", public.Code)
	assert.Contains(t, public.Message, "请求参数有误，请检查请求内容")
	assert.Contains(t, public.Message, "local-id")
	assert.NotContains(t, public.Message, "-16.580096")
	assert.NotContains(t, public.Message, "upstream.invalid")
	assert.Contains(t, err.ToOpenAIError().Message, "-16.580096")
}
