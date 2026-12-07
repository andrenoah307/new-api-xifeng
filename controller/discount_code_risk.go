package controller

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/requestip"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

func discountCodeRiskIdentity(c *gin.Context) model.DiscountCodeRiskIdentity {
	policy, err := operation_setting.GetDiscountCodeRiskPolicy()
	if err != nil || !policy.Enabled {
		return model.DiscountCodeRiskIdentity{}
	}
	if value, ok := c.Get("discount_risk_identity"); ok {
		return value.(model.DiscountCodeRiskIdentity)
	}
	// Only trust forwarded addresses when the administrator explicitly configured
	// the existing trusted-header setting. Otherwise use the transport peer.
	ip, _, _ := net.SplitHostPort(c.Request.RemoteAddr)
	if operation_setting.GetRiskControlSetting().TrustedIPHeaderEnabled {
		ip = requestip.GetClientIP(c)
	}
	identity := model.DiscountCodeRiskIdentity{IP: ip}
	if policy.DeviceLimitEnabled {
		device, _ := c.Cookie("discount_device")
		decoded, err := hex.DecodeString(device)
		if err != nil || len(decoded) != 32 {
			bytes := make([]byte, 32)
			if _, err := rand.Read(bytes); err != nil {
				return identity
			}
			device = hex.EncodeToString(bytes)
			c.SetSameSite(http.SameSiteLaxMode)
			c.SetCookie("discount_device", device, 365*86400, "/", "", c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https", true)
		} else {
			device = hex.EncodeToString(decoded)
		}
		identity.Device = device
	}
	c.Set("discount_risk_identity", identity)
	return identity
}
