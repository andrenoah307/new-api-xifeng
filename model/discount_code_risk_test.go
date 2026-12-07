package model

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscountRiskCannotBypassThroughLegacyCaller(t *testing.T) {
	setupDiscountCodeTest(t)
	setting := operation_setting.GetDiscountCodeSetting()
	old := *setting
	t.Cleanup(func() { *setting = old })
	setting.RiskControl = `{"enabled":true}`
	dc := DiscountCode{Code: "risk", Status: DiscountCodeStatusEnabled, DiscountRate: 90}
	require.NoError(t, dc.Insert())
	_, err := ValidateDiscountCode(dc.Code, 1)
	require.Error(t, err, "enabled protection must not allow missing identity or unavailable Redis")
	require.Error(t, ReserveDiscountCodeTopUp(&TopUp{UserId: 1, TradeNo: "risk-order", DiscountCodeId: dc.Id, Status: common.TopUpStatusPending, CreateTime: common.GetTimestamp()}))
}

func setupDiscountRiskTest(t *testing.T) (*miniredis.Miniredis, DiscountCode, DiscountCodeRiskIdentity) {
	t.Helper()
	t.Setenv("CRYPTO_SECRET", "discount-risk-test")
	setupDiscountCodeTest(t)
	oldSetting := *operation_setting.GetDiscountCodeSetting()
	oldRedis, oldSecret := common.RDB, common.CryptoSecret
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	common.RDB, common.RedisEnabled, common.CryptoSecret = client, true, "discount-risk-test"
	operation_setting.GetDiscountCodeSetting().RiskControl = `{"enabled":true}`
	t.Cleanup(func() {
		*operation_setting.GetDiscountCodeSetting() = oldSetting
		common.RDB = oldRedis
		common.CryptoSecret = oldSecret
		require.NoError(t, client.Close())
	})
	require.NoError(t, DB.Create(&User{Id: 1, Username: "risk-one", AffCode: "risk-one"}).Error)
	require.NoError(t, DB.Create(&User{Id: 2, Username: "risk-two", AffCode: "risk-two"}).Error)
	dc := DiscountCode{Code: "risk", Status: DiscountCodeStatusEnabled, DiscountRate: 90}
	require.NoError(t, dc.Insert())
	return server, dc, DiscountCodeRiskIdentity{IP: "192.0.2.1", Device: strings.Repeat("a", 64)}
}

func TestDiscountRiskPreviewAndPendingLifecycle(t *testing.T) {
	_, dc, identity := setupDiscountRiskTest(t)
	for i := 0; i < 2; i++ {
		_, err := ValidateDiscountCode(dc.Code, 1, identity)
		require.NoError(t, err)
	}
	order := TopUp{UserId: 1, TradeNo: "pending-risk", DiscountCodeId: dc.Id, Status: common.TopUpStatusPending, CreateTime: common.GetTimestamp()}
	require.NoError(t, ReserveDiscountCodeTopUp(&order, identity))
	_, err := ValidateDiscountCode(dc.Code, 2, identity)
	require.ErrorIs(t, err, discountRiskDenied)
	require.NoError(t, DB.Model(&order).Update("status", common.TopUpStatusExpired).Error)
	_, err = ValidateDiscountCode(dc.Code, 2, identity)
	require.NoError(t, err)
	second := TopUp{UserId: 2, TradeNo: "second-risk", DiscountCodeId: dc.Id, Status: common.TopUpStatusPending, CreateTime: common.GetTimestamp()}
	require.NoError(t, ReserveDiscountCodeTopUp(&second, identity))
	require.NoError(t, DB.Model(&second).Update("status", common.TopUpStatusSuccess).Error)
	_, err = ValidateDiscountCode(dc.Code, 1, identity)
	require.ErrorIs(t, err, discountRiskDenied)
}

func TestDiscountRiskHistoricalUserAcrossCodesAndRedisLoss(t *testing.T) {
	server, dc, identity := setupDiscountRiskTest(t)
	require.NoError(t, DB.Create(&TopUp{UserId: 1, TradeNo: "historical", DiscountCodeId: dc.Id + 100, Status: common.TopUpStatusSuccess}).Error)
	server.FlushAll()
	_, err := ValidateDiscountCode(dc.Code, 1, identity)
	require.ErrorIs(t, err, discountRiskDenied)
	require.ErrorIs(t, ReserveDiscountCodeTopUp(&TopUp{UserId: 1, TradeNo: "bypass", DiscountCodeId: dc.Id}, identity), discountRiskDenied)
}

func TestDiscountRiskAtomicIdentityClaims(t *testing.T) {
	_, _, identity := setupDiscountRiskTest(t)
	// Both callers are eligible in SQL; the shared IP/device must serialize them.
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, uid := range []int{1, 2} {
		wg.Add(1)
		go func(uid int) {
			defer wg.Done()
			_, err := checkDiscountCodeRisk(uid, []DiscountCodeRiskIdentity{identity}, string(rune('a'+uid)))
			results <- err
		}(uid)
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorIs(t, err, discountRiskDenied)
		}
	}
	assert.Equal(t, 1, successes)
}

func TestDiscountRiskRollbackDoesNotConsumeIdentity(t *testing.T) {
	_, dc, identity := setupDiscountRiskTest(t)
	err := ReserveDiscountCodeTopUp(&TopUp{UserId: 1, TradeNo: "invalid-code", DiscountCodeId: 9999}, identity)
	require.Error(t, err)
	_, err = ValidateDiscountCode(dc.Code, 2, identity)
	require.NoError(t, err)
}

func TestDiscountRiskRateLimitAndOutage(t *testing.T) {
	server, dc, identity := setupDiscountRiskTest(t)
	operation_setting.GetDiscountCodeSetting().RiskControl = `{"enabled":true,"user_attempts_per_minute":2}`
	for i := 0; i < 2; i++ {
		_, err := ValidateDiscountCode("invalid", 1, identity)
		require.Error(t, err)
		require.NotErrorIs(t, err, discountRiskDenied)
	}
	_, err := ValidateDiscountCode(dc.Code, 1, identity)
	require.ErrorIs(t, err, discountRiskDenied)
	server.FastForward(time.Minute)
	_, err = ValidateDiscountCode(dc.Code, 1, identity)
	require.NoError(t, err)
	common.RedisEnabled = false
	_, err = ValidateDiscountCode(dc.Code, 1, identity)
	require.ErrorIs(t, err, discountRiskUnavailable)
	common.RedisEnabled = true
	server.Close()
	_, err = ValidateDiscountCode(dc.Code, 1, identity)
	require.ErrorIs(t, err, discountRiskUnavailable)
	operation_setting.GetDiscountCodeSetting().RiskControl = `{"enabled":false}`
	_, err = ValidateDiscountCode(dc.Code, 1)
	require.NoError(t, err)
}

func TestDiscountRiskBlacklistAndDeviceAcrossIPs(t *testing.T) {
	_, dc, identity := setupDiscountRiskTest(t)
	operation_setting.GetDiscountCodeSetting().RiskControl = `{"enabled":true,"blocked_ips":["::ffff:192.0.2.1"]}`
	_, err := ValidateDiscountCode(dc.Code, 1, identity)
	require.ErrorIs(t, err, discountRiskDenied)
	operation_setting.GetDiscountCodeSetting().RiskControl = `{"enabled":true,"blocked_user_ids":[1]}`
	_, err = ValidateDiscountCode(dc.Code, 1, identity)
	require.ErrorIs(t, err, discountRiskDenied)
	operation_setting.GetDiscountCodeSetting().RiskControl = `{"enabled":true}`
	release, err := checkDiscountCodeRisk(1, []DiscountCodeRiskIdentity{identity}, "in-flight")
	require.NoError(t, err)
	identity.IP = "192.0.2.2"
	_, err = ValidateDiscountCode(dc.Code, 2, identity)
	require.ErrorIs(t, err, discountRiskDenied)
	// A stale cleanup must not delete a reservation acquired by another owner.
	key := discountRiskKey("device", identity.Device)
	require.NoError(t, common.RDB.Set(context.Background(), key, "new-owner", time.Hour).Err())
	release()
	assert.Equal(t, "new-owner", common.RDB.Get(context.Background(), key).Val())
}

func TestDiscountRiskCommittedOrderCannotBeReleased(t *testing.T) {
	_, dc, identity := setupDiscountRiskTest(t)
	release, err := checkDiscountCodeRisk(1, []DiscountCodeRiskIdentity{identity}, "committed")
	require.NoError(t, err)
	require.NoError(t, DB.Create(&TopUp{UserId: 1, TradeNo: "committed", DiscountCodeId: dc.Id, Status: common.TopUpStatusSuccess}).Error)
	release()
	_, err = ValidateDiscountCode(dc.Code, 2, identity)
	require.ErrorIs(t, err, discountRiskDenied)
}

func TestDiscountRiskRetentionAndStableSecret(t *testing.T) {
	server, dc, identity := setupDiscountRiskTest(t)
	operation_setting.GetDiscountCodeSetting().RiskControl = `{"enabled":true,"retention_days":1}`
	order := TopUp{UserId: 1, TradeNo: "retention", DiscountCodeId: dc.Id, Status: common.TopUpStatusSuccess}
	require.NoError(t, ReserveDiscountCodeTopUp(&order, identity))
	server.FastForward(24 * time.Hour)
	_, err := ValidateDiscountCode(dc.Code, 2, identity)
	require.NoError(t, err, "IP/device restriction ends after the configured period")
	_, err = ValidateDiscountCode(dc.Code, 1, identity)
	require.ErrorIs(t, err, discountRiskDenied, "user SQL history survives Redis expiration")
	t.Setenv("CRYPTO_SECRET", "")
	t.Setenv("SESSION_SECRET", "")
	_, err = ValidateDiscountCode(dc.Code, 2, identity)
	require.ErrorIs(t, err, discountRiskUnavailable)
	require.Error(t, ReserveDiscountCodeTopUp(&TopUp{UserId: 2, DiscountCodeId: dc.Id}, identity))
}
