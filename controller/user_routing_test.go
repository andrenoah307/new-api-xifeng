package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBatchUserRoutingAndEnterpriseFallback(t *testing.T) {
	db := setupUserRedemptionControllerDB(t)
	require.NoError(t, db.AutoMigrate(&model.UserRoutingPolicy{}, &model.UserAttribute{}, &model.AttributeRoutingPolicy{}, &model.Log{}))
	for i, name := range []string{"one", "two", "admin"} {
		role := common.RoleCommonUser
		if i == 2 {
			role = common.RoleAdminUser
		}
		require.NoError(t, db.Create(&model.User{Id: 81 + i, Username: name, Role: role, Group: "original", AffCode: name}).Error)
	}
	t.Cleanup(func() {
		require.NoError(t, db.Where("1=1").Delete(&model.UserAttribute{}).Error)
		require.NoError(t, db.Where("1=1").Delete(&model.AttributeRoutingPolicy{}).Error)
		require.NoError(t, model.RefreshUserRoutingPolicies())
	})
	put := func(handler gin.HandlerFunc, role int, body string, want bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set("role", role)
		c.Set("id", 90)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/user/routing/batch", strings.NewReader(body))
		handler(c)
		var result struct {
			Success bool `json:"success"`
		}
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &result))
		require.Equal(t, want, result.Success, body)
	}
	ctx := func(id int) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Set("id", id)
		return c
	}
	admin := common.RoleRootUser
	const mark = `{"action":"mark","user_ids":[81,82]}`
	put(BatchUserRouting, admin, mark, false)
	put(BatchEnterpriseAttribute, admin, `{"action":"clear","user_ids":[81]}`, false)
	put(BatchEnterpriseAttribute, common.RoleCommonUser, mark, false)
	put(BatchEnterpriseAttribute, common.RoleAdminUser, mark, false)
	put(BatchUserRouting, common.RoleAdminUser, `{"action":"enterprise","rules":[]}`, false)
	put(BatchUserRouting, common.RoleAdminUser, `{"action":"clear","user_ids":[81]}`, false)
	put(BatchEnterpriseAttribute, admin, `{"action":"mark","user_ids":[81,99]}`, false)
	put(BatchUserRouting, admin, `{"action":"enterprise","rules":[{"model":"a","target_group":"default","enabled":true}]}`, true)
	assert.Equal(t, "source", service.UserRoutingTargetGroup(ctx(81), "source", "a"))
	put(BatchEnterpriseAttribute, admin, mark, true)
	put(BatchEnterpriseAttribute, admin, mark, true)
	var user model.User
	require.NoError(t, db.First(&user, 81).Error)
	assert.Equal(t, "original", user.Group)
	for _, role := range []int{common.RoleAdminUser, common.RoleRootUser} {
		data, err := common.Marshal(adminUserRows([]*model.User{&user}, role))
		require.NoError(t, err)
		if role == common.RoleRootUser {
			assert.Contains(t, string(data), `"admin_attributes":["enterprise"]`)
		} else {
			assert.NotContains(t, string(data), `admin_attributes`)
		}
	}
	assert.Equal(t, "default", service.UserRoutingTargetGroup(ctx(81), "source", "a"))
	assert.Equal(t, "source", service.UserRoutingTargetGroup(ctx(82), "source", "b"))
	assert.Equal(t, "source", service.UserRoutingTargetGroup(ctx(83), "source", "a"))
	put(BatchUserRouting, admin, `{"action":"apply","user_ids":[81,82],"rules":[]}`, false)
	put(BatchUserRouting, admin, `{"action":"apply","user_ids":[81,82],"rules":[{"model":"a","target_group":"default","enabled":false}]}`, true)
	assert.Equal(t, "default", service.UserRoutingTargetGroup(ctx(82), "source", "a"))
	require.NoError(t, model.SaveUserRoutingRules(81, []model.UserRoutingRule{{Model: "a", TargetGroup: "personal", Enabled: true}}))
	require.NoError(t, model.RefreshUserRoutingPolicies())
	old := ctx(81)
	assert.Equal(t, "personal", service.UserRoutingTargetGroup(old, "source", "a"))
	put(BatchUserRouting, admin, `{"action":"clear","user_ids":[81,82]}`, true)
	assert.Equal(t, "personal", service.UserRoutingTargetGroup(old, "source", "a"))
	assert.Equal(t, "default", service.UserRoutingTargetGroup(ctx(81), "source", "a"))
	put(BatchEnterpriseAttribute, admin, `{"action":"unmark","user_ids":[81]}`, true)
	assert.Equal(t, "source", service.UserRoutingTargetGroup(ctx(81), "source", "a"))
	assert.Equal(t, "default", service.UserRoutingTargetGroup(ctx(82), "source", "a"))
}

func TestUserRoutingAdminPermissionsAndSave(t *testing.T) {
	db := setupUserRedemptionControllerDB(t)
	require.NoError(t, db.AutoMigrate(&model.UserRoutingPolicy{}, &model.Log{}))
	require.NoError(t, db.Create(&model.User{Id: 77, Username: "routing-user", Role: common.RoleCommonUser}).Error)
	t.Cleanup(func() { require.NoError(t, model.SaveUserRoutingRules(77, nil)) })
	for _, tc := range []struct {
		name         string
		role         int
		method, body string
		want         bool
	}{
		{"ordinary read", common.RoleCommonUser, http.MethodGet, "", false},
		{"ordinary write", common.RoleCommonUser, http.MethodPut, `{"rules":[]}`, false},
		{"admin read", common.RoleAdminUser, http.MethodGet, "", false},
		{"admin write", common.RoleAdminUser, http.MethodPut, `{"rules":[]}`, false},
		{"missing rules", common.RoleRootUser, http.MethodPut, `{}`, false},
		{"null rules", common.RoleRootUser, http.MethodPut, `{"rules":null}`, false},
		{"invalid group", common.RoleRootUser, http.MethodPut, `{"rules":[{"target_group":"nonexistent","enabled":true}]}`, false},
		{"auto target", common.RoleRootUser, http.MethodPut, `{"rules":[{"target_group":"auto","enabled":true}]}`, false},
		{"save", common.RoleRootUser, http.MethodPut, `{"rules":[{"model":"model-a","target_group":"default","enabled":true}]}`, true},
		{"read", common.RoleRootUser, http.MethodGet, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(tc.method, "/api/user/77/routing", strings.NewReader(tc.body))
			c.Params = gin.Params{{Key: "id", Value: "77"}}
			c.Set("role", tc.role)
			c.Set("id", 78)
			UserRouting(c)
			var result struct {
				Success bool `json:"success"`
			}
			require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &result))
			assert.Equal(t, tc.want, result.Success)
		})
	}
	rules, err := model.GetUserRoutingRules(77)
	require.NoError(t, err)
	require.Len(t, rules, 1)
	assert.Equal(t, "model-a", rules[0].Model)
}

func TestEnterpriseSearchPermissionsAndPagination(t *testing.T) {
	db := setupUserRedemptionControllerDB(t)
	require.NoError(t, db.AutoMigrate(&model.UserAttribute{}))
	for i, name := range []string{"biz-one", "biz-two", "biz-three", "biz-four"} {
		require.NoError(t, db.Create(&model.User{Id: 91 + i, Username: name, AffCode: name, Group: "original", Status: 1, Role: 1}).Error)
	}
	require.NoError(t, model.SetEnterpriseAttribute([]int{91, 93}, true))
	t.Cleanup(func() { require.NoError(t, model.SetEnterpriseAttribute([]int{91, 93}, false)) })
	for _, tc := range []struct {
		role      int
		query     string
		ok        bool
		total, id int
	}{
		{common.RoleAdminUser, "enterprise=true", false, 0, 0},
		{common.RoleRootUser, "enterprise=invalid", false, 0, 0},
		{common.RoleRootUser, "enterprise=true&p=2&group=original&status=1&role=1&keyword=biz", true, 2, 91},
		{common.RoleRootUser, "enterprise=false", true, 2, 94},
		{common.RoleRootUser, "enterprise=true&keyword=four", true, 0, 0},
		{common.RoleRootUser, "keyword=biz", true, 4, 94},
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set("role", tc.role)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/user/search?page_size=1&"+tc.query, nil)
		SearchUsers(c)
		var res struct {
			Success bool
			Data    struct {
				Total int
				Items []struct{ ID int }
			}
		}
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &res))
		assert.Equal(t, tc.ok, res.Success, tc.query)
		assert.Equal(t, tc.total, res.Data.Total, tc.query)
		if tc.id != 0 {
			require.Len(t, res.Data.Items, 1)
			assert.Equal(t, tc.id, res.Data.Items[0].ID)
		}
	}
}
