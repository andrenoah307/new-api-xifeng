package model

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/go-redis/redis/v8"
	"gorm.io/gorm"
)

type DiscountCodeRiskIdentity struct {
	IP     string
	Device string
}

const discountRiskUnavailable = DiscountCodeValidationError("查询使用记录失败")
const discountRiskDenied = DiscountCodeValidationError("您已达到该折扣码的使用次数上限")

var discountRiskRateScript = redis.NewScript(`
local blocked = 0
for i,key in ipairs(KEYS) do
 local n = redis.call('INCR',key)
 if n == 1 then redis.call('EXPIRE',key,60) end
 if n > tonumber(ARGV[i]) then blocked = 1 end
end
return blocked`)

// Compare-and-set every identity together: different users/codes sharing an IP
// or device cannot both reserve. The hash tag also keeps keys in one Redis slot.
var discountRiskClaimScript = redis.NewScript(`
for i,key in ipairs(KEYS) do
 if (redis.call('GET',key) or '') ~= ARGV[i+2] then return 0 end
end
for _,key in ipairs(KEYS) do redis.call('SET',key,ARGV[1],'EX',ARGV[2]) end
return 1`)

var discountRiskReleaseScript = redis.NewScript(`
for _,key in ipairs(KEYS) do
 if redis.call('GET',key) == ARGV[1] then redis.call('DEL',key) end
end
return 1`)

func discountRiskKey(kind, value string) string {
	mac := hmac.New(sha256.New, []byte(common.CryptoSecret))
	mac.Write([]byte(kind + ":" + value))
	return "discount-risk:{discount-risk}:" + kind + ":" + hex.EncodeToString(mac.Sum(nil))
}

func discountRiskUserEligible(tx *gorm.DB, userID int, now int64) error {
	var count int64
	err := tx.Model(&TopUp{}).Where("user_id = ? AND discount_code_id > 0", userID).
		Where("(source IS NULL OR source <> ?)", "discount_bonus").
		Where("(status = ? OR (status = ? AND create_time > ?))", common.TopUpStatusSuccess, common.TopUpStatusPending, now-DiscountCodePendingTTLSeconds()).Count(&count).Error
	if err != nil {
		return err
	}
	if count > 0 {
		return discountRiskDenied
	}
	return nil
}

// A preview only charges the attempt limiter. A reservation retains order
// references; subsequent checks resolve them against authoritative SQL status.
func checkDiscountCodeRisk(userID int, identities []DiscountCodeRiskIdentity, tradeNo string) (func(), error) {
	noop := func() {}
	policy, err := operation_setting.GetDiscountCodeRiskPolicy()
	if err != nil {
		return noop, discountRiskUnavailable
	}
	if !policy.Enabled {
		return noop, nil
	}
	if len(identities) != 1 || userID <= 0 || !common.RedisEnabled || common.RDB == nil || !operation_setting.DiscountCodeRiskHasStableSecret() {
		return noop, discountRiskUnavailable
	}
	ip, err := netip.ParseAddr(identities[0].IP)
	if err != nil {
		return noop, discountRiskUnavailable
	}
	ipText := ip.Unmap().String()
	for _, id := range policy.BlockedUserIDs {
		if id == userID {
			return noop, discountRiskDenied
		}
	}
	for _, blocked := range policy.BlockedIPs {
		if blocked == ipText {
			return noop, discountRiskDenied
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if tradeNo == "" {
		blocked, err := discountRiskRateScript.Run(ctx, common.RDB, []string{discountRiskKey("attempt-user", strconv.Itoa(userID)), discountRiskKey("attempt-ip", ipText)}, policy.UserAttemptsPerMinute, policy.IPAttemptsPerMinute).Int()
		if err != nil {
			common.SysError("discount risk rate store unavailable")
			return noop, discountRiskUnavailable
		}
		if blocked != 0 {
			common.SysLog(fmt.Sprintf("discount risk rejected user=%d reason=attempt_limit", userID))
			return noop, discountRiskDenied
		}
	}
	if policy.FirstDiscountOnly {
		if err := discountRiskUserEligible(DB.WithContext(ctx), userID, common.GetTimestamp()); err != nil {
			if errors.Is(err, discountRiskDenied) {
				return noop, err
			}
			return noop, discountRiskUnavailable
		}
	}
	keys := []string{}
	if policy.FirstDiscountOnly {
		keys = append(keys, discountRiskKey("user", strconv.Itoa(userID)))
	}
	if policy.IPLimitEnabled {
		keys = append(keys, discountRiskKey("ip", ipText))
	}
	if policy.DeviceLimitEnabled {
		if len(identities[0].Device) != 64 {
			return noop, discountRiskUnavailable
		}
		device, err := hex.DecodeString(identities[0].Device)
		if err != nil {
			return noop, discountRiskUnavailable
		}
		keys = append(keys, discountRiskKey("device", hex.EncodeToString(device)))
	}
	if len(keys) == 0 {
		return noop, nil
	}
	values, err := common.RDB.MGet(ctx, keys...).Result()
	if err != nil {
		common.SysError("discount risk reservation store unavailable")
		return noop, discountRiskUnavailable
	}
	ttl := int64(policy.RetentionDays) * 86400
	if pending := DiscountCodePendingTTLSeconds(); pending > ttl {
		ttl = pending
	}
	args := []interface{}{tradeNo, ttl}
	for i, value := range values {
		old := ""
		if value != nil {
			var ok bool
			old, ok = value.(string)
			if !ok {
				return noop, discountRiskUnavailable
			}
			var order TopUp
			err := DB.WithContext(ctx).Select("status", "create_time").Where("trade_no = ?", old).First(&order).Error
			// Missing rows may be an in-flight transaction or an interrupted process.
			// Never release them speculatively while another request can still commit.
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return noop, discountRiskDenied
			}
			if err != nil {
				return noop, discountRiskUnavailable
			}
			if order.Status == common.TopUpStatusSuccess || (order.Status == common.TopUpStatusPending && order.CreateTime > common.GetTimestamp()-DiscountCodePendingTTLSeconds()) {
				common.SysLog(fmt.Sprintf("discount risk rejected user=%d reason=identity_used key=%s", userID, keys[i]))
				return noop, discountRiskDenied
			}
		}
		args = append(args, old)
	}
	if tradeNo == "" {
		return noop, nil
	}
	claimed, err := discountRiskClaimScript.Run(ctx, common.RDB, keys, args...).Int()
	if err != nil {
		return noop, discountRiskUnavailable
	}
	if claimed != 1 {
		return noop, discountRiskDenied
	}
	return func() {
		releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer releaseCancel()
		// A failed COMMIT can have an ambiguous outcome. Release only after SQL
		// confirms the order is absent; an unavailable database must fail closed.
		var order TopUp
		if err := DB.WithContext(releaseCtx).Select("id").Where("trade_no = ?", tradeNo).First(&order).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
			return
		}
		if err := discountRiskReleaseScript.Run(releaseCtx, common.RDB, keys, tradeNo).Err(); err != nil {
			common.SysError("discount risk reservation release failed")
		}
	}, nil
}
