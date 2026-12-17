package middleware

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/model"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

// Use the matched template and the trusted session, never user-supplied IDs.
// Payment callbacks, relay streams and liveness checks must not share this gate.
func DatabaseAdmission() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.FullPath()
		var budget *model.DBBudget
		switch {
		case path == "/api/user/login", path == "/api/user/login/2fa", path == "/api/user/register", path == "/api/verify", strings.HasPrefix(path, "/api/user/2fa/"), strings.HasPrefix(path, "/api/user/passkey/"):
			budget = model.AuthDBBudget
		case c.Request.Method == http.MethodGet && (strings.HasPrefix(path, "/api/log/") || strings.HasPrefix(path, "/api/data/") || strings.HasSuffix(path, "/search") || path == "/api/user/" || path == "/api/token/"):
			budget = model.QueryDBBudget
		default:
			return
		}
		id := 0
		if _, ok := c.Get(sessions.DefaultKey); ok {
			field := "id"
			if path == "/api/user/login/2fa" {
				field = "pending_user_id"
			}
			id, _ = sessions.Default(c).Get(field).(int)
		}
		release := budget.Try(id)
		if release == nil {
			rejectRateLimitCapacity(c)
			return
		}
		defer release()
		c.Next()
	}
}
