package middleware

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/pkg/requestip"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
)

const (
	rateLimitCapacityMaxRequests         = 30
	rateLimitCapacityWindowSeconds int64 = 60
)

var timeFormat = "2006-01-02T15:04:05.000Z"

var inMemoryRateLimiter common.InMemoryRateLimiter

var defNext = func(c *gin.Context) {
	c.Next()
}

func allowRollingWindow(c *gin.Context, key string, maxRequests int, windowSeconds int64) bool {
	if !common.RedisEnabled {
		inMemoryRateLimiter.Init(common.RateLimitKeyExpirationDuration)
		return inMemoryRateLimiter.Request(key, maxRequests, windowSeconds)
	}
	if common.RDB == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Second)
	defer cancel()
	allowed, err := rollingWindowScript.Run(ctx, common.RDB, []string{key}, maxRequests, windowSeconds).Int()
	return err == nil && allowed == 1
}

var rollingWindowScript = redis.NewScript(`
local now = redis.call('TIME')
local ms = now[1] * 1000 + math.floor(now[2] / 1000)
local window_ms = tonumber(ARGV[2]) * 1000
local oldest = redis.call('LINDEX', KEYS[1], 0)
while oldest and tonumber(oldest) <= ms - window_ms do
 redis.call('LPOP', KEYS[1])
 oldest = redis.call('LINDEX', KEYS[1], 0)
end
if redis.call('LLEN', KEYS[1]) >= tonumber(ARGV[1]) then return 0 end
redis.call('RPUSH', KEYS[1], ms)
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[2]))
return 1
`)

func redisRateLimiter(c *gin.Context, maxRequestNum int, duration int64, mark string) {
	ctx := context.Background()
	rdb := common.RDB
	key := "rateLimit:" + mark + requestip.GetClientIP(c)
	listLength, err := rdb.LLen(ctx, key).Result()
	if err != nil {
		fmt.Println(err.Error())
		c.Status(http.StatusInternalServerError)
		c.Abort()
		return
	}
	if listLength < int64(maxRequestNum) {
		rdb.LPush(ctx, key, time.Now().Format(timeFormat))
		rdb.Expire(ctx, key, common.RateLimitKeyExpirationDuration)
	} else {
		oldTimeStr, _ := rdb.LIndex(ctx, key, -1).Result()
		oldTime, err := time.Parse(timeFormat, oldTimeStr)
		if err != nil {
			fmt.Println(err)
			c.Status(http.StatusInternalServerError)
			c.Abort()
			return
		}
		nowTimeStr := time.Now().Format(timeFormat)
		nowTime, err := time.Parse(timeFormat, nowTimeStr)
		if err != nil {
			fmt.Println(err)
			c.Status(http.StatusInternalServerError)
			c.Abort()
			return
		}
		// time.Since will return negative number!
		// See: https://stackoverflow.com/questions/50970900/why-is-time-since-returning-negative-durations-on-windows
		if int64(nowTime.Sub(oldTime).Seconds()) < duration {
			rdb.Expire(ctx, key, common.RateLimitKeyExpirationDuration)
			c.Status(http.StatusTooManyRequests)
			c.Abort()
			return
		} else {
			rdb.LPush(ctx, key, time.Now().Format(timeFormat))
			rdb.LTrim(ctx, key, 0, int64(maxRequestNum-1))
			rdb.Expire(ctx, key, common.RateLimitKeyExpirationDuration)
		}
	}
}

func memoryRateLimiter(c *gin.Context, maxRequestNum int, duration int64, mark string) {
	key := mark + requestip.GetClientIP(c)
	if !inMemoryRateLimiter.Request(key, maxRequestNum, duration) {
		c.Status(http.StatusTooManyRequests)
		c.Abort()
		return
	}
}

func rateLimitFactory(maxRequestNum int, duration int64, mark string) func(c *gin.Context) {
	if common.RedisEnabled {
		return func(c *gin.Context) {
			redisRateLimiter(c, maxRequestNum, duration, mark)
		}
	} else {
		// It's safe to call multi times.
		inMemoryRateLimiter.Init(common.RateLimitKeyExpirationDuration)
		return func(c *gin.Context) {
			memoryRateLimiter(c, maxRequestNum, duration, mark)
		}
	}
}

func CaptchaVerificationRateLimit() gin.HandlerFunc {
	return rateLimitFactory(30, 60, "CAPTCHA")
}

func GlobalWebRateLimit() func(c *gin.Context) {
	if common.GlobalWebRateLimitEnable {
		return rateLimitFactory(common.GlobalWebRateLimitNum, common.GlobalWebRateLimitDuration, "GW")
	}
	return defNext
}

func GlobalAPIRateLimit() func(c *gin.Context) {
	if common.GlobalApiRateLimitEnable {
		return rateLimitFactory(common.GlobalApiRateLimitNum, common.GlobalApiRateLimitDuration, "GA")
	}
	return defNext
}

func CriticalRateLimit() func(c *gin.Context) {
	if common.CriticalRateLimitEnable {
		return rateLimitFactory(common.CriticalRateLimitNum, common.CriticalRateLimitDuration, "CT")
	}
	return defNext
}

func DownloadRateLimit() func(c *gin.Context) {
	return rateLimitFactory(common.DownloadRateLimitNum, common.DownloadRateLimitDuration, "DW")
}

func UploadRateLimit() func(c *gin.Context) {
	return rateLimitFactory(common.UploadRateLimitNum, common.UploadRateLimitDuration, "UP")
}

// userRateLimitFactory creates a rate limiter keyed by authenticated user ID
// instead of client IP, making it resistant to proxy rotation attacks.
// Must be used AFTER authentication middleware (UserAuth).
func userRateLimitFactory(maxRequestNum int, duration int64, mark string) func(c *gin.Context) {
	if common.RedisEnabled {
		return func(c *gin.Context) {
			userId := c.GetInt("id")
			if userId == 0 {
				c.Status(http.StatusUnauthorized)
				c.Abort()
				return
			}
			key := fmt.Sprintf("rateLimit:%s:user:%d", mark, userId)
			userRedisRateLimiter(c, maxRequestNum, duration, key)
		}
	}
	// It's safe to call multi times.
	inMemoryRateLimiter.Init(common.RateLimitKeyExpirationDuration)
	return func(c *gin.Context) {
		userId := c.GetInt("id")
		if userId == 0 {
			c.Status(http.StatusUnauthorized)
			c.Abort()
			return
		}
		key := fmt.Sprintf("%s:user:%d", mark, userId)
		if !inMemoryRateLimiter.Request(key, maxRequestNum, duration) {
			c.Status(http.StatusTooManyRequests)
			c.Abort()
			return
		}
	}
}

// userRedisRateLimiter is like redisRateLimiter but accepts a pre-built key
// (to support user-ID-based keys).
func userRedisRateLimiter(c *gin.Context, maxRequestNum int, duration int64, key string) {
	ctx := context.Background()
	rdb := common.RDB
	listLength, err := rdb.LLen(ctx, key).Result()
	if err != nil {
		fmt.Println(err.Error())
		c.Status(http.StatusInternalServerError)
		c.Abort()
		return
	}
	if listLength < int64(maxRequestNum) {
		rdb.LPush(ctx, key, time.Now().Format(timeFormat))
		rdb.Expire(ctx, key, common.RateLimitKeyExpirationDuration)
	} else {
		oldTimeStr, _ := rdb.LIndex(ctx, key, -1).Result()
		oldTime, err := time.Parse(timeFormat, oldTimeStr)
		if err != nil {
			fmt.Println(err)
			c.Status(http.StatusInternalServerError)
			c.Abort()
			return
		}
		nowTimeStr := time.Now().Format(timeFormat)
		nowTime, err := time.Parse(timeFormat, nowTimeStr)
		if err != nil {
			fmt.Println(err)
			c.Status(http.StatusInternalServerError)
			c.Abort()
			return
		}
		if int64(nowTime.Sub(oldTime).Seconds()) < duration {
			rdb.Expire(ctx, key, common.RateLimitKeyExpirationDuration)
			c.Status(http.StatusTooManyRequests)
			c.Abort()
			return
		} else {
			rdb.LPush(ctx, key, time.Now().Format(timeFormat))
			rdb.LTrim(ctx, key, 0, int64(maxRequestNum-1))
			rdb.Expire(ctx, key, common.RateLimitKeyExpirationDuration)
		}
	}
}

func RateLimitCapacityGate() func(c *gin.Context) {
	useRedis := common.RedisEnabled
	if !useRedis {
		inMemoryRateLimiter.Init(common.RateLimitKeyExpirationDuration)
	}

	return func(c *gin.Context) {
		userID := c.GetInt("id")
		if userID <= 0 {
			common.SysError("RateLimitCapacityGate: invalid user ID, allowing request")
			return
		}
		key := fmt.Sprintf("rateLimit:RLC:user:%d", userID)

		if !useRedis {
			if !inMemoryRateLimiter.Request(key, rateLimitCapacityMaxRequests, rateLimitCapacityWindowSeconds) {
				rejectRateLimitCapacity(c)
			}
			return
		}

		if common.RDB == nil {
			common.SysError("RateLimitCapacityGate: Redis client is unavailable, allowing request")
			return
		}

		ctx := context.Background()
		listLength, err := common.RDB.LLen(ctx, key).Result()
		if err != nil {
			common.SysError("RateLimitCapacityGate: Redis LLen failed, allowing request: " + err.Error())
			return
		}

		if listLength < int64(rateLimitCapacityMaxRequests) {
			if err = common.RDB.LPush(ctx, key, time.Now().Format(timeFormat)).Err(); err != nil {
				common.SysError("RateLimitCapacityGate: Redis LPush failed, allowing request: " + err.Error())
				return
			}
			if err = common.RDB.Expire(ctx, key, common.RateLimitKeyExpirationDuration).Err(); err != nil {
				common.SysError("RateLimitCapacityGate: Redis Expire failed, allowing request: " + err.Error())
			}
			return
		}

		oldTimeStr, err := common.RDB.LIndex(ctx, key, -1).Result()
		if err != nil {
			common.SysError("RateLimitCapacityGate: Redis LIndex failed, allowing request: " + err.Error())
			return
		}
		oldTime, err := time.Parse(timeFormat, oldTimeStr)
		if err != nil {
			common.SysError("RateLimitCapacityGate: Redis time parsing failed, allowing request: " + err.Error())
			return
		}
		nowTimeStr := time.Now().Format(timeFormat)
		nowTime, err := time.Parse(timeFormat, nowTimeStr)
		if err != nil {
			common.SysError("RateLimitCapacityGate: current time parsing failed, allowing request: " + err.Error())
			return
		}

		if int64(nowTime.Sub(oldTime).Seconds()) < rateLimitCapacityWindowSeconds {
			if err = common.RDB.Expire(ctx, key, common.RateLimitKeyExpirationDuration).Err(); err != nil {
				common.SysError("RateLimitCapacityGate: Redis Expire failed, allowing request: " + err.Error())
				return
			}
			rejectRateLimitCapacity(c)
			return
		}

		if err = common.RDB.LPush(ctx, key, time.Now().Format(timeFormat)).Err(); err != nil {
			common.SysError("RateLimitCapacityGate: Redis LPush failed, allowing request: " + err.Error())
			return
		}
		if err = common.RDB.LTrim(ctx, key, 0, int64(rateLimitCapacityMaxRequests-1)).Err(); err != nil {
			common.SysError("RateLimitCapacityGate: Redis LTrim failed, allowing request: " + err.Error())
			return
		}
		if err = common.RDB.Expire(ctx, key, common.RateLimitKeyExpirationDuration).Err(); err != nil {
			common.SysError("RateLimitCapacityGate: Redis Expire failed, allowing request: " + err.Error())
		}
	}
}

func rejectRateLimitCapacity(c *gin.Context) {
	rejectRateLimitCapacityFor(c, rateLimitCapacityWindowSeconds)
}

func rejectRateLimitCapacityFor(c *gin.Context, retryAfterSeconds int64) {
	c.Header("Retry-After", strconv.FormatInt(retryAfterSeconds, 10))
	c.JSON(http.StatusServiceUnavailable, gin.H{
		"success": false,
		"message": common.TranslateMessage(c, i18n.MsgRateLimitCapacityThrottled),
		"data":    nil,
	})
	c.Abort()
}

// SearchRateLimit returns a per-user rate limiter for search endpoints.
// Configurable via SEARCH_RATE_LIMIT_ENABLE / SEARCH_RATE_LIMIT / SEARCH_RATE_LIMIT_DURATION.
func SearchRateLimit() func(c *gin.Context) {
	if !common.SearchRateLimitEnable {
		return defNext
	}
	return userRateLimitFactory(common.SearchRateLimitNum, common.SearchRateLimitDuration, "SR")
}

func LogQueryRateLimit() func(c *gin.Context) {
	if !common.LogQueryRateLimitEnable {
		return defNext
	}
	limiter := userRateLimitFactory(common.LogQueryRateLimitNum, common.LogQueryRateLimitDuration, "LQ")
	return func(c *gin.Context) {
		if c.GetInt("role") >= common.RoleAdminUser {
			c.Next()
			return
		}
		limiter(c)
	}
}

func LogExportRateLimit() func(c *gin.Context) {
	limiter := userRateLimitFactory(3, 60, "LE")
	return func(c *gin.Context) {
		if c.GetInt("role") >= common.RoleAdminUser {
			c.Next()
			return
		}
		limiter(c)
	}
}

func LogOfflineExportRateLimit() func(c *gin.Context) {
	limiter := userRateLimitFactory(2, 60, "LOE")
	return func(c *gin.Context) {
		if c.GetInt("role") >= common.RoleAdminUser {
			c.Next()
			return
		}
		limiter(c)
	}
}

func LogExportDownloadRateLimit() func(c *gin.Context) {
	limiter := userRateLimitFactory(6, 60, "LED")
	return func(c *gin.Context) {
		if c.GetInt("role") >= common.RoleAdminUser {
			c.Next()
			return
		}
		limiter(c)
	}
}

func DashboardDataRateLimit() func(c *gin.Context) {
	if !common.DashboardDataRateLimitEnable {
		return defNext
	}
	return userRateLimitFactory(common.DashboardDataRateLimitNum, common.DashboardDataRateLimitDuration, "DD")
}
