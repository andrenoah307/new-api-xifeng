package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/model"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestDBAdmissionIsolatesPendingAccount(t *testing.T) {
	r := gin.New()
	r.Use(sessions.Sessions("db-test", cookie.NewStore([]byte("test-session"))))
	r.Use(func(c *gin.Context) { sessions.Default(c).Set("pending_user_id", 17) }, DatabaseAdmission())
	ok := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	r.POST("/api/user/login/2fa", ok)
	r.GET("/api/status", ok)
	call := func(method, path string) int {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w.Code
	}
	func() {
		release := model.AuthDBBudget.Try(17)
		require.NotNil(t, release)
		defer release()
		require.Equal(t, 503, call("POST", "/api/user/login/2fa"))
		require.Equal(t, 204, call("GET", "/api/status"))
		other := model.AuthDBBudget.Try(18)
		require.NotNil(t, other)
		other()
	}()
	require.Equal(t, 204, call("POST", "/api/user/login/2fa"))
}
