package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestRoutedResponseProtectsTokenView(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{{200, `{"model":"private-alias","choices":[{"message":{"content":"keep this"}}],"usage":{"total_tokens":45}}`}, {502, `{"error":{"message":"vip_internal_42 timeout"}}`}, {403, `{"error":{"message":"Forbidden: Insufficient user quota, remaining quota: $-16.580096, url: https://upstream.invalid/v1/responses"}}`}} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		common.SetContextKey(c, constant.ContextKeyUserRouting, &dto.UserRoutingInfo{SourceGroup: "source", TargetGroup: "vip_internal_42", Model: "requested"})
		resp := &http.Response{StatusCode: tc.status, Header: http.Header{"X-Pool": {"vip_internal_42"}, "Content-Type": {"application/json"}, "X-Request-Id": {"private-id"}}}
		IOCopyBytesGracefully(c, resp, []byte(tc.body))
		assert.Equal(t, tc.status, rec.Code)
		assert.Empty(t, rec.Header().Get("X-Pool"))
		assert.Empty(t, rec.Header().Get("X-Request-Id"))
		assert.NotContains(t, rec.Body.String(), "vip_internal_42")
		assert.NotContains(t, rec.Body.String(), "-16.580096")
		assert.NotContains(t, rec.Body.String(), "upstream.invalid")
		if tc.status == 403 {
			assert.Contains(t, rec.Body.String(), `"code":"upstream_error"`)
			assert.NotContains(t, rec.Body.String(), "insufficient_quota")
		}
		if tc.status == 200 {
			assert.JSONEq(t, `{"model":"requested","choices":[{"message":{"content":"keep this"}}],"usage":{"total_tokens":45}}`, rec.Body.String())
		}
	}
}
