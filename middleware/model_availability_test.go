package middleware

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestDistributorModelAvailability(t *testing.T) {
	require.NoError(t, i18n.Init())
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "routing.db")), &gorm.Config{})
	require.NoError(t, err)
	old, mem := model.DB, common.MemoryCacheEnabled
	model.DB, common.MemoryCacheEnabled = db, true
	t.Cleanup(func() {
		model.DB, common.MemoryCacheEnabled = old, mem
		sqlDB, e := db.DB()
		require.NoError(t, e)
		require.NoError(t, sqlDB.Close())
	})
	require.NoError(t, db.AutoMigrate(&model.Ability{}, &model.Channel{}, &model.UserRoutingPolicy{}))
	require.NoError(t, db.Create(&[]model.Ability{{Group: "private-source", Model: "offline", ChannelId: 99, Enabled: false}, {Group: "other", Model: "elsewhere", ChannelId: 98, Enabled: true}}).Error)
	model.InitChannelCache()
	for name, status := range map[string]int{"offline": 503, "missing": 404, "elsewhere": 404} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			defer common.CleanupBodyStorage(c)
			c.Request = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"`+name+`"}`))
			c.Request.Header.Set("Content-Type", gin.MIMEJSON)
			c.Set("group", "private-source")
			c.Set("user_group", "default")
			common.SetContextKey(c, constant.ContextKeyModelNameRPMChecked, true)
			Distribute()(c)
			require.Equal(t, status, rec.Code, rec.Body.String())
			require.NotContains(t, rec.Body.String(), "private-source")
		})
	}
}
