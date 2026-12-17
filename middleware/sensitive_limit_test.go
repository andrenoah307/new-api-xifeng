package middleware

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/require"
)

func TestSensitiveLimitSharedAcrossVerificationRoutes(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	original, enabled := common.RDB, common.RedisEnabled
	defer func() { common.RDB, common.RedisEnabled = original, enabled }()
	common.RDB, common.RedisEnabled = client, true
	const login = "/api/user/login/2fa"
	const verify = "/api/verify"
	call := func(path string, pending, authenticated int) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(sessions.Sessions("test", cookie.NewStore([]byte("test-only"))))
		r.Use(func(c *gin.Context) {
			if pending > 0 {
				sessions.Default(c).Set("pending_user_id", pending)
			}
			c.Set("id", authenticated)
		})
		r.POST(path, SensitiveOperationLimit(), func(c *gin.Context) { c.Status(204) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", path+"?user_id=99", nil))
		return w
	}
	for i := 0; i < 4; i++ {
		require.Equal(t, 204, call(login, 17, 18).Code)
	}
	require.Equal(t, 204, call(verify, 18, 17).Code)
	denied := call(verify, 0, 17)
	require.Equal(t, 503, denied.Code)
	require.NotEmpty(t, denied.Header().Get("Retry-After"))
	require.Equal(t, 503, call(login, 17, 0).Code)
	require.Equal(t, 204, call(verify, 17, 18).Code)
	server.FastForward(time.Minute)
	require.Equal(t, 204, call(login, 17, 0).Code)
	require.NoError(t, client.Close())
	require.Equal(t, 503, call(verify, 0, 17).Code)
	require.Equal(t, 503, call(login, 17, 0).Code)
}

func TestSensitiveLimitAcrossReplicas(t *testing.T) {
	server := miniredis.RunT(t)
	original, enabled := common.RDB, common.RedisEnabled
	defer func() { common.RDB, common.RedisEnabled = original, enabled }()
	common.RedisEnabled = true
	var replicas [2]*gin.Engine
	for i := range replicas {
		client := redis.NewClient(&redis.Options{Addr: server.Addr()})
		defer client.Close()
		common.RDB = client
		r := gin.New()
		r.POST("/api/verify", func(c *gin.Context) { c.Set("id", 42) }, SensitiveOperationLimit(), func(c *gin.Context) { c.Status(204) })
		replicas[i] = r
	}
	results := make(chan int, 6)
	start := make(chan struct{})
	for i := 0; i < 6; i++ {
		go func(r *gin.Engine) {
			<-start
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", "/api/verify", nil))
			results <- w.Code
		}(replicas[i%2])
	}
	close(start)
	counts := map[int]int{}
	for i := 0; i < 6; i++ {
		counts[<-results]++
	}
	require.Equal(t, map[int]int{204: 5, 503: 1}, counts)
}
