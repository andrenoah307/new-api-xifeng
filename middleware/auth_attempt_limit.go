package middleware

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/requestip"
	"github.com/gin-gonic/gin"
)

const (
	authAttemptLimit         = 5
	authAttemptWindowSeconds = int64(10 * 60)
	authIPAttemptLimit       = 20
)

type authAttemptOperation string

const (
	authAttemptPasswordLogin      authAttemptOperation = "password_login"
	authAttemptPasswordResetEmail authAttemptOperation = "password_reset_email"
	authAttemptPasswordReset      authAttemptOperation = "password_reset"
)

type authAttemptRequest struct {
	Username string `json:"username"`
	Email    string `json:"email"`
}

type authAttemptBucket struct {
	dimension string
	value     string
	attempts  int
}

func CredentialOperationLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		operation, identity, ok := credentialOperationIdentity(c)
		if !ok {
			c.Next()
			return
		}

		buckets := []authAttemptBucket{
			{dimension: "identity", value: identity, attempts: authAttemptLimit},
			{dimension: "ip", value: requestip.GetClientIP(c), attempts: authIPAttemptLimit},
		}
		for _, bucket := range buckets {
			key := authAttemptKey(operation, bucket.dimension, bucket.value)
			if !allowRollingWindow(c, key, bucket.attempts, authAttemptWindowSeconds) {
				rejectRateLimitCapacityFor(c, authAttemptWindowSeconds)
				return
			}
		}
		c.Next()
	}
}

func credentialOperationIdentity(c *gin.Context) (authAttemptOperation, string, bool) {
	var request authAttemptRequest
	switch c.FullPath() {
	case "/api/user/login":
		if !decodeAuthAttemptRequest(c, &request) {
			return "", "", false
		}
		identity := strings.ToLower(strings.TrimSpace(request.Username))
		return authAttemptPasswordLogin, identity, identity != ""
	case "/api/reset_password":
		identity := model.NormalizeEmail(c.Query("email"))
		return authAttemptPasswordResetEmail, identity, identity != ""
	case "/api/user/reset":
		if !decodeAuthAttemptRequest(c, &request) {
			return "", "", false
		}
		identity := model.NormalizeEmail(request.Email)
		return authAttemptPasswordReset, identity, identity != ""
	default:
		return "", "", false
	}
}

func decodeAuthAttemptRequest(c *gin.Context, request *authAttemptRequest) bool {
	if c.Request.Body == nil {
		return false
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return false
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	return common.Unmarshal(body, request) == nil
}

func authAttemptKey(operation authAttemptOperation, dimension, value string) string {
	digest := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(value))))
	return fmt.Sprintf("rateLimit:auth:v1:%s:%s:%x", operation, dimension, digest[:])
}
