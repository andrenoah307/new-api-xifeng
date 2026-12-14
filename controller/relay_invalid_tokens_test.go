package controller

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayInvalidMaxTokens(t *testing.T) {
	for path, format := range map[string]types.RelayFormat{"/v1/messages": types.RelayFormatClaude, "/v1/chat/completions": types.RelayFormatOpenAI} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			defer common.CleanupBodyStorage(c)
			c.Request = httptest.NewRequest("POST", path, strings.NewReader(`{"model":"test","max_tokens":-1,"messages":[{"role":"user","content":"hi"}]}`))
			c.Request.Header.Set("Content-Type", gin.MIMEJSON)
			Relay(c, format)
			require.Equal(t, 400, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "max_tokens must be a non-negative integer")
			require.NotContains(t, rec.Body.String(), "uint")
		})
	}
}
