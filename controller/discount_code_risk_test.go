package controller

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/alicebob/miniredis/v2"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscountRiskAllPreviewEndpoints(t *testing.T) {
	t.Setenv("CRYPTO_SECRET", "discount-risk-test")
	setupDiscountControllerTest(t)
	old := operation_setting.GetDiscountCodeSetting().RiskControl
	oldRedis := common.RDB
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	common.RDB, common.RedisEnabled = client, true
	_, err := common.RedisHSetObjIfAbsent("user:12345", &model.UserBase{Id: 12345, Group: "default", Username: "discount", Status: common.UserStatusEnabled}, time.Hour)
	require.NoError(t, err)
	operation_setting.GetDiscountCodeSetting().RiskControl = `{"enabled":true,"blocked_user_ids":[12345]}`
	t.Cleanup(func() {
		// Amount handlers force a SQL group read and asynchronously refresh Redis.
		require.Eventually(t, func() bool { return gopool.WorkerCount() == 0 }, 5*time.Second, time.Millisecond)
		operation_setting.GetDiscountCodeSetting().RiskControl = old
		common.RDB = oldRedis
		require.NoError(t, client.Close())
	})
	dc := model.DiscountCode{Code: "blocked", DiscountRate: 90}
	require.NoError(t, dc.Insert())
	for _, handler := range []gin.HandlerFunc{ValidateUserDiscountCode, RequestAmount, RequestStripeAmount, RequestWaffoAmount, RequestWaffoPancakeAmount} {
		response := discountControllerRequest(t, handler, gin.H{"code": dc.Code, "discount_code": dc.Code, "amount": 100})
		assert.Contains(t, common.GetJsonString(response), "您已达到该折扣码的使用次数上限")
	}
}

func TestDiscountRiskIdentityIgnoresUntrustedHeaders(t *testing.T) {
	oldPolicy := operation_setting.GetDiscountCodeSetting().RiskControl
	oldRisk := *operation_setting.GetRiskControlSetting()
	operation_setting.GetDiscountCodeSetting().RiskControl = `{"enabled":true}`
	operation_setting.GetRiskControlSetting().TrustedIPHeaderEnabled = false
	t.Cleanup(func() {
		operation_setting.GetDiscountCodeSetting().RiskControl = oldPolicy
		*operation_setting.GetRiskControlSetting() = oldRisk
	})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "https://example.test/api/user/discount/validate", nil)
	c.Request.RemoteAddr = "192.0.2.10:1234"
	c.Request.Header.Set("X-Forwarded-For", "198.51.100.1")
	c.Request.Header.Set("CF-Connecting-IP", "198.51.100.2")
	identity := discountCodeRiskIdentity(c)
	assert.Equal(t, "192.0.2.10", identity.IP)
	assert.Len(t, identity.Device, 64)
	assert.Equal(t, identity, discountCodeRiskIdentity(c))
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.True(t, cookies[0].HttpOnly)
	assert.True(t, cookies[0].Secure)
	operation_setting.GetRiskControlSetting().TrustedIPHeaderEnabled = true
	operation_setting.GetRiskControlSetting().TrustedIPHeader = "X-Real-IP"
	second, _ := gin.CreateTestContext(httptest.NewRecorder())
	second.Request = httptest.NewRequest("POST", "/", nil)
	second.Request.RemoteAddr = "192.0.2.10:1234"
	second.Request.Header.Set("X-Real-IP", "203.0.113.7")
	second.Request.Header.Set("Cookie", "discount_device="+strings.Repeat("B", 64))
	assert.Equal(t, model.DiscountCodeRiskIdentity{IP: "203.0.113.7", Device: strings.Repeat("b", 64)}, discountCodeRiskIdentity(second))
}

func TestDiscountRiskOptionValidation(t *testing.T) {
	old := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = old })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	require.ErrorContains(t, applyOptionUpdate(c, "discount_code_setting.risk_control", `{"enabled":true}`), "Redis")
	require.Error(t, applyOptionUpdate(c, "discount_code_setting.risk_control", `{"retention_days":0}`))
}
