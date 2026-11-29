package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestBotTopUpVerification(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupMonitoringRouterTestDB(t)
	require.NoError(t, i18n.Init())
	require.NoError(t, db.AutoMigrate(&model.TopUp{}, &model.Option{}, &model.CasbinRule{}, &model.AuthzRole{}))
	oldMaster, oldGlobal, oldLimit := common.IsMasterNode, common.GlobalApiRateLimitEnable, common.LogQueryRateLimitEnable
	common.IsMasterNode, common.GlobalApiRateLimitEnable, common.LogQueryRateLimitEnable = true, false, false
	t.Cleanup(func() {
		common.IsMasterNode, common.GlobalApiRateLimitEnable, common.LogQueryRateLimitEnable = oldMaster, oldGlobal, oldLimit
	})
	require.NoError(t, authz.Init(db))
	for _, role := range []int{1, 2, common.RoleFinanceUser, 5, 10, 100} {
		key := fmt.Sprintf("verify-key-%d", role)
		require.NoError(t, db.Create(&model.User{Id: role, Username: key, AffCode: key, AccessToken: &key, Role: role, Status: common.UserStatusEnabled}).Error)
	}
	for _, status := range []string{common.TopUpStatusSuccess, common.TopUpStatusPending, common.TopUpStatusFailed, common.TopUpStatusExpired, "unknown"} {
		require.NoError(t, db.Create(&model.TopUp{UserId: 1, TradeNo: "Order-" + status, Status: status, Money: 123.45}).Error)
	}
	engine := gin.New()
	engine.Use(sessions.Sessions("session", cookie.NewStore([]byte("verify-test-session-secret"))))
	engine.GET("/test-session", func(c *gin.Context) {
		s := sessions.Default(c)
		s.Set("id", 2)
		s.Set("role", common.RoleBotUser)
		s.Set("status", common.UserStatusEnabled)
		require.NoError(t, s.Save())
		c.Status(http.StatusOK)
	})
	SetApiRouter(engine)
	sessionResponse := httptest.NewRecorder()
	engine.ServeHTTP(sessionResponse, httptest.NewRequest(http.MethodGet, "/test-session", nil))
	cookies := sessionResponse.Result().Cookies()
	require.NotEmpty(t, cookies)
	for _, tc := range []struct {
		query        string
		exists, paid bool
		code         int
	}{
		{"trade_no=Order-success", true, true, 200},
		{"trade_no=Order-pending", true, false, 200},
		{"trade_no=Order-failed", true, false, 200},
		{"trade_no=Order-expired", true, false, 200},
		{"trade_no=Order-unknown", true, false, 200},
		{"trade_no=missing", false, false, 200},
		{"trade_no=order-success", false, false, 200},
		{"trade_no=%25", false, false, 200},
		{"trade_no=" + url.QueryEscape("' OR 1=1 --"), false, false, 200},
		{"", false, false, 503},
		{"trade_no=", false, false, 503},
		{"trade_no=a&trade_no=b", false, false, 503},
		{"trade_no=a&user_id=1", false, false, 503},
		{"trade_no=%20Order-success", false, false, 503},
		{"trade_no=Order-success%00", false, false, 503},
		{"trade_no=Order-success&bad=%ZZ", false, false, 503},
		{"trade_no=" + strings.Repeat("a", 255), false, false, 200},
		{"trade_no=" + strings.Repeat("a", 256), false, false, 503},
	} {
		t.Run(tc.query, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/bot/topup/verify?"+tc.query, nil)
			req.Header.Set("Authorization", "Bearer verify-key-2")
			req.Header.Set("New-Api-User", "2")
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)
			require.Equal(t, tc.code, rec.Code)
			assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
			if tc.code == 200 {
				var body struct {
					Success bool
					Data    map[string]bool
				}
				require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &body))
				assert.True(t, body.Success)
				assert.Equal(t, map[string]bool{"exists": tc.exists, "paid": tc.paid}, body.Data)
			}
		})
	}
	for _, role := range []int{1, common.RoleFinanceUser, 5, 10, 100} {
		req := httptest.NewRequest(http.MethodGet, "/api/bot/topup/verify?trade_no=Order-success", nil)
		req.Header.Set("Authorization", fmt.Sprintf("Bearer verify-key-%d", role))
		req.Header.Set("New-Api-User", fmt.Sprint(role))
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusForbidden, rec.Code)
	}
	for _, key := range []string{"", "sk-relay-key", "invalid-system-key"} {
		req := httptest.NewRequest(http.MethodGet, "/api/bot/topup/verify?trade_no=Order-success", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("New-Api-User", "2")
		req.AddCookie(cookies[0])
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
	}
	for _, change := range []struct {
		field string
		value any
		code  int
	}{
		{"role", common.RoleCommonUser, http.StatusForbidden},
		{"status", common.UserStatusDisabled, http.StatusForbidden},
		{"access_token", "rotated-key", http.StatusUnauthorized},
	} {
		require.NoError(t, db.Model(&model.User{}).Where("id = ?", 2).Update(change.field, change.value).Error)
		req := httptest.NewRequest(http.MethodGet, "/api/bot/topup/verify?trade_no=Order-success", nil)
		req.Header.Set("Authorization", "Bearer verify-key-2")
		req.Header.Set("New-Api-User", "2")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		assert.Equal(t, change.code, rec.Code)
		require.NoError(t, db.Model(&model.User{}).Where("id = ?", 2).Updates(map[string]any{"role": common.RoleBotUser, "status": common.UserStatusEnabled, "access_token": "verify-key-2"}).Error)
	}
	// A bot without the dedicated grant must not inherit access from its log permission.
	require.NoError(t, db.Where("ptype = ? AND v0 = ? AND v1 = ?", "p", authz.RoleSubject(authz.BuiltInRoleBot), "topups").Delete(&model.CasbinRule{}).Error)
	require.NoError(t, authz.ReloadPolicy())
	deniedReq := httptest.NewRequest(http.MethodGet, "/api/bot/topup/verify?trade_no=Order-success", nil)
	deniedReq.Header.Set("Authorization", "Bearer verify-key-2")
	deniedReq.Header.Set("New-Api-User", "2")
	deniedRec := httptest.NewRecorder()
	engine.ServeHTTP(deniedRec, deniedReq)
	assert.Equal(t, http.StatusForbidden, deniedRec.Code)
	require.NoError(t, authz.Init(db))
	t.Run("revoked during query", func(t *testing.T) {
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:revoke-bot", func(tx *gorm.DB) {
			if tx.Statement.Table == "top_ups" {
				require.NoError(t, db.Model(&model.User{}).Where("id = ?", 2).Update("status", common.UserStatusDisabled).Error)
			}
		}))
		defer func() {
			require.NoError(t, db.Callback().Query().Remove("test:revoke-bot"))
			require.NoError(t, db.Model(&model.User{}).Where("id = ?", 2).Update("status", common.UserStatusEnabled).Error)
		}()
		req := httptest.NewRequest(http.MethodGet, "/api/bot/topup/verify?trade_no=Order-success", nil)
		req.Header.Set("Authorization", "Bearer verify-key-2")
		req.Header.Set("New-Api-User", "2")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.NotContains(t, rec.Body.String(), `"exists"`)
	})
	require.NoError(t, db.Migrator().DropTable(&model.TopUp{}))
	req := httptest.NewRequest(http.MethodGet, "/api/bot/topup/verify?trade_no=Order-success", nil)
	req.Header.Set("Authorization", "Bearer verify-key-2")
	req.Header.Set("New-Api-User", "2")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.NotContains(t, rec.Body.String(), "top_ups")
}
