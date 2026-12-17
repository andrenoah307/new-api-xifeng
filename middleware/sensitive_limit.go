package middleware

import (
	"context"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
)

const sensitiveAttempts = 5

// Redis time avoids clock skew across replicas. The list holds at most five
// admitted attempts, including simultaneous requests with identical timestamps.
var sensitiveWindow = redis.NewScript(`
local now = redis.call('TIME')
local ms = now[1] * 1000 + math.floor(now[2] / 1000)
local oldest = redis.call('LINDEX', KEYS[1], 0)
while oldest and tonumber(oldest) <= ms - 60000 do
 redis.call('LPOP', KEYS[1])
 oldest = redis.call('LINDEX', KEYS[1], 0)
end
if redis.call('LLEN', KEYS[1]) >= tonumber(ARGV[1]) then return 0 end
redis.call('RPUSH', KEYS[1], ms)
redis.call('EXPIRE', KEYS[1], 60)
return 1
`)

// SensitiveOperationLimit shares one rolling minute across both verification
// routes. Register after UserAuth for /verify, including access-token users.
func SensitiveOperationLimit() gin.HandlerFunc {
	enabled, client := common.RedisEnabled, common.RDB
	if !enabled {
		inMemoryRateLimiter.Init(common.RateLimitKeyExpirationDuration)
	}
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
		if !enabled {
			if !inMemoryRateLimiter.Request(key, sensitiveAttempts, 60) {
				rejectRateLimitCapacity(c)
			}
			return
		}
		if client == nil {
			rejectRateLimitCapacity(c)
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), time.Second)
		defer cancel()
		allowed, err := sensitiveWindow.Run(ctx, client, []string{key}, sensitiveAttempts).Int()
		if err != nil || allowed != 1 {
			rejectRateLimitCapacity(c)
		}
	}
}
