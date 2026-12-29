package middleware

import (
	"strconv"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

const sensitiveAttempts = 5

// Redis time avoids clock skew across replicas. The list holds at most five
// admitted attempts, including simultaneous requests with identical timestamps.
// SensitiveOperationLimit shares one rolling minute across both verification
// routes. Register after UserAuth for /verify, including access-token users.
func SensitiveOperationLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetInt("id")
		if c.FullPath() == "/api/user/login/2fa" {
			id, _ = sessions.Default(c).Get("pending_user_id").(int)
		}
		// Preserve the existing missing/expired session response.
		if id <= 0 {
			return
		}
		key := "rateLimit:sensitive:v1:" + strconv.Itoa(id)
		if !allowRollingWindow(c, key, sensitiveAttempts, 60) {
			rejectRateLimitCapacity(c)
		}
	}
}
