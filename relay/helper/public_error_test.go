package helper

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestPublicErrorFramesPreserveSuccessfulData(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)
	c.Set(common.RequestIdKey, "local-stream-id")
	for _, frame := range []string{`{"choices":[{"delta":{"content":"group secret"}}],"usage":{"total_tokens":9007199254740993}}`, `[DONE]`, `{"type":"response.output_text.delta","delta":"channel secret"}`} {
		assert.Equal(t, frame, PublicErrorData(c, frame))
	}
	frame := `{"type":"error","error":{"message":"group secret unavailable","metadata":{"key":"credential"}}}`
	public := PublicErrorData(c, frame)
	assert.NotContains(t, public, "secret")
	assert.NotContains(t, public, "credential")
	assert.Contains(t, public, "上游服务暂不可用，请稍后重试")
	assert.Contains(t, public, "local-stream-id")
}

func TestPrivateRouteStreamMetadata(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)
	common.SetContextKey(c, constant.ContextKeyUserRouting, &dto.UserRoutingInfo{Model: "requested", TargetGroup: "vip_internal_42"})
	for _, frame := range []string{`{"type":"message_start","message":{"model":"internal-alias","usage":{"input_tokens":12}}}`, `{"type":"response.completed","response":{"model":"internal-alias","id":"resp_1","usage":{"total_tokens":45}}}`} {
		assert.JSONEq(t, strings.Replace(frame, "internal-alias", "requested", 1), PublicErrorData(c, frame))
	}
	assert.NotContains(t, PublicErrorData(c, `{"type":"error","error":{"message":"vip_internal_42"}}`), "vip_internal_42")
	assert.Equal(t, "[DONE]", PublicErrorData(c, "[DONE]"))
}
