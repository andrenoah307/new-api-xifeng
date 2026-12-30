package middleware

import (
	"fmt"
	"net/http"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
)

// UserRelayBlock checks the user-level relay suspension after authentication and
// before admission/distribution. It deliberately does not run on dashboard APIs,
// login, or usage-log routes. Redis failures fail open for availability; admin
// mutations still fail so a requested block is never reported as successful when
// it was not stored.
func UserRelayBlock() gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetInt("id")
		if userID <= 0 {
			c.Next()
			return
		}
		block, err := service.GetUserRelayBlock(userID)
		if err != nil {
			logger.LogWarn(c, fmt.Sprintf("relay block lookup failed for user %d: %v", userID, err))
			c.Next()
			return
		}
		if block == nil {
			c.Next()
			return
		}

		duration := formatRelayBlockRemaining(block.ExpiresAt - time.Now().Unix())
		message := common.TranslateMessage(c, i18n.MsgUserRelayBlocked, map[string]any{"Duration": duration})
		abortWithOpenAiMessage(c, http.StatusForbidden, message, types.ErrorCodeRelayUserBlocked)
	}
}

func formatRelayBlockRemaining(seconds int64) string {
	if seconds < 60 {
		return "less than 1 minute"
	}
	minutes := (seconds + 59) / 60
	if minutes < 60 {
		return fmt.Sprintf("%d minutes", minutes)
	}
	hours := minutes / 60
	remainingMinutes := minutes % 60
	if hours < 24 {
		if remainingMinutes == 0 {
			return fmt.Sprintf("%d hours", hours)
		}
		return fmt.Sprintf("%d hours %d minutes", hours, remainingMinutes)
	}
	days := hours / 24
	remainingHours := hours % 24
	if remainingHours == 0 {
		return fmt.Sprintf("%d days", days)
	}
	return fmt.Sprintf("%d days %d hours", days, remainingHours)
}
