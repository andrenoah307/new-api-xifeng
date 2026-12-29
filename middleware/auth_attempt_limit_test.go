package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCredentialOperationLimitUsesAccountAndIPBuckets(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	previousClient, previousEnabled := common.RDB, common.RedisEnabled
	common.RDB, common.RedisEnabled = client, true
	t.Cleanup(func() { common.RDB, common.RedisEnabled = previousClient, previousEnabled })

	engine := gin.New()
	engine.POST("/api/user/login", CredentialOperationLimit(), func(c *gin.Context) {
		var request authAttemptRequest
		require.NoError(t, common.DecodeJson(c.Request.Body, &request))
		assert.Equal(t, "admin@example.com", request.Username)
		c.Status(http.StatusNoContent)
	})

	for attempt := 0; attempt < authAttemptLimit; attempt++ {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/user/login", strings.NewReader(`{"username":"admin@example.com","password":"bad"}`))
		request.RemoteAddr = "192.0.2.10:1234"
		engine.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusNoContent, recorder.Code)
	}

	rejected := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/user/login", strings.NewReader(`{"username":"admin@example.com","password":"bad"}`))
	request.RemoteAddr = "192.0.2.10:1234"
	engine.ServeHTTP(rejected, request)
	assert.Equal(t, http.StatusServiceUnavailable, rejected.Code)
	assert.Equal(t, "600", rejected.Header().Get("Retry-After"))

	differentIP := httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/api/user/login", strings.NewReader(`{"username":"admin@example.com","password":"bad"}`))
	request.RemoteAddr = "192.0.2.11:1234"
	engine.ServeHTTP(differentIP, request)
	assert.Equal(t, http.StatusServiceUnavailable, differentIP.Code)
	for _, key := range server.Keys() {
		assert.NotContains(t, key, "admin@example.com")
	}
}
