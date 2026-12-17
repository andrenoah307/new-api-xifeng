package router

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVerificationRoutesShareSensitiveLimit(t *testing.T) {
	server := miniredis.RunT(t)
	old, enabled, critical := common.RDB, common.RedisEnabled, common.CriticalRateLimitEnable
	defer func() { common.RDB, common.RedisEnabled, common.CriticalRateLimitEnable = old, enabled, critical }()
	common.RedisEnabled, common.CriticalRateLimitEnable = true, false
	common.RDB = redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer common.RDB.Close()
	r := gin.New()
	r.Use(sessions.Sessions("test", cookie.NewStore([]byte("test-only"))))
	r.Use(func(c *gin.Context) {
		s := sessions.Default(c)
		if c.FullPath() == "/api/user/login/2fa" {
			s.Set("pending_user_id", 17)
			return
		}
		s.Set("id", 17)
		s.Set("username", "fixture")
		s.Set("role", common.RoleCommonUser)
		s.Set("status", common.UserStatusEnabled)
	})
	SetApiRouter(r)
	// Malformed requests must count, but never reach a database or use real codes.
	call := func(path string) int {
		req := httptest.NewRequest("POST", path, strings.NewReader("{"))
		req.Header.Set("New-Api-User", "17")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	for _, path := range []string{"/api/verify", "/api/user/login/2fa", "/api/verify", "/api/user/login/2fa", "/api/verify"} {
		require.Equal(t, 200, call(path))
	}
	require.Equal(t, 503, call("/api/user/login/2fa"))
	require.Equal(t, 503, call("/api/verify"))
}
