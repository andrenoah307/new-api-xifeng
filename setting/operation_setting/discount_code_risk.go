package operation_setting

import (
	"errors"
	"net/netip"
	"os"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

type DiscountCodeRiskPolicy struct {
	Enabled               bool     `json:"enabled"`
	FirstDiscountOnly     bool     `json:"first_discount_only"`
	IPLimitEnabled        bool     `json:"ip_limit_enabled"`
	DeviceLimitEnabled    bool     `json:"device_limit_enabled"`
	RetentionDays         int      `json:"retention_days"`
	UserAttemptsPerMinute int      `json:"user_attempts_per_minute"`
	IPAttemptsPerMinute   int      `json:"ip_attempts_per_minute"`
	BlockedUserIDs        []int    `json:"blocked_user_ids"`
	BlockedIPs            []string `json:"blocked_ips"`
}

// All replicas must share a persistent secret to address the same Redis identities.
func DiscountCodeRiskHasStableSecret() bool {
	return common.CryptoSecret != "" && (os.Getenv("CRYPTO_SECRET") != "" || os.Getenv("SESSION_SECRET") != "")
}

func ParseDiscountCodeRiskPolicy(raw string) (DiscountCodeRiskPolicy, error) {
	p := DiscountCodeRiskPolicy{FirstDiscountOnly: true, IPLimitEnabled: true, DeviceLimitEnabled: true, RetentionDays: 30, UserAttemptsPerMinute: 10, IPAttemptsPerMinute: 30}
	if strings.TrimSpace(raw) == "" {
		return p, nil
	}
	if len(raw) > 65536 || common.GetJsonType([]byte(raw)) != "object" {
		return p, errors.New("invalid discount risk policy")
	}
	if err := common.UnmarshalJsonStr(raw, &p); err != nil {
		return p, errors.New("invalid discount risk policy")
	}
	if p.RetentionDays < 1 || p.RetentionDays > 365 || p.UserAttemptsPerMinute < 1 || p.UserAttemptsPerMinute > 1000 || p.IPAttemptsPerMinute < 1 || p.IPAttemptsPerMinute > 10000 || len(p.BlockedUserIDs) > 1000 || len(p.BlockedIPs) > 1000 {
		return p, errors.New("discount risk limits out of range")
	}
	for _, id := range p.BlockedUserIDs {
		if id <= 0 {
			return p, errors.New("invalid discount risk user ID")
		}
	}
	for i, ip := range p.BlockedIPs {
		addr, err := netip.ParseAddr(strings.TrimSpace(ip))
		if err != nil {
			return p, errors.New("invalid discount risk IP")
		}
		p.BlockedIPs[i] = addr.Unmap().String()
	}
	return p, nil
}

func GetDiscountCodeRiskPolicy() (DiscountCodeRiskPolicy, error) {
	common.OptionMapRWMutex.RLock()
	raw := discountCodeSetting.RiskControl
	common.OptionMapRWMutex.RUnlock()
	return ParseDiscountCodeRiskPolicy(raw)
}
