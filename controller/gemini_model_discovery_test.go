package controller

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiDiscoveryFallbackPreservesVisibility(t *testing.T) {
	setupModelListControllerTestDB(t)
	previous := operation_setting.SelfUseModeEnabled
	operation_setting.SelfUseModeEnabled = true
	t.Cleanup(func() { operation_setting.SelfUseModeEnabled = previous })
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest("GET", "/v1beta/models", nil)
	ctx.Set(string(constant.ContextKeyUserGroup), "default")
	ctx.Set(string(constant.ContextKeyTokenGroup), "default")
	ctx.Set(string(constant.ContextKeyTokenModelLimitEnabled), true)
	ctx.Set(string(constant.ContextKeyTokenModelLimit), map[string]bool{"gemini-4-neon": true, "gemini-4-carbon": true, "unknown-model": true})
	ListModels(ctx, constant.ChannelTypeGemini)
	var response struct {
		Models []map[string]interface{} `json:"models"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	require.Len(t, response.Models, 3)
	byName := map[string]map[string]interface{}{}
	for _, m := range response.Models {
		byName[m["name"].(string)] = m
	}
	require.Contains(t, byName, "models/gemini-4-neon")
	assert.Equal(t, true, byName["models/gemini-4-neon"]["thinking"])
	assert.Equal(t, float64(1048576), byName["models/gemini-4-neon"]["inputTokenLimit"])
	assert.Equal(t, float64(65536), byName["models/gemini-4-neon"]["outputTokenLimit"])
	assert.Equal(t, []interface{}{"low", "medium", "high", "xhigh"}, byName["models/gemini-4-neon"]["supportedThinkingLevels"])
	assert.Equal(t, []interface{}{"low", "medium", "high"}, byName["models/gemini-4-carbon"]["supportedThinkingLevels"])
	assert.Nil(t, byName["models/unknown-model"]["thinking"])
}

func TestGeminiDiscoveryUsesAuthorizedMappedChannel(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	withSelfUseModeEnabled(t)
	var upstreamCalls, forbiddenCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		assert.Equal(t, "own-key", r.Header.Get("x-goog-api-key"))
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-4-neon","displayName":"Upstream Neon","thinking":false,"inputTokenLimit":8192},{"name":"models/private-model","thinking":true}]}`))
	}))
	defer upstream.Close()
	forbidden := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forbiddenCalls.Add(1); w.WriteHeader(500) }))
	defer forbidden.Close()
	own := model.Channel{Type: constant.ChannelTypeGemini, Status: common.ChannelStatusEnabled, Key: "own-key", BaseURL: &upstream.URL, ModelMapping: common.GetPointer(`{"public-alias":"gemini-4-neon"}`)}
	other := model.Channel{Type: constant.ChannelTypeGemini, Status: common.ChannelStatusEnabled, Key: "other-key", BaseURL: &forbidden.URL, Priority: common.GetPointer(int64(100))}
	excluded := model.Channel{Type: constant.ChannelTypeGemini, Status: common.ChannelStatusEnabled, Key: "excluded-key", BaseURL: &forbidden.URL, Setting: common.GetPointer(`{"excluded_user_groups":["default"]}`)}
	disabled := model.Channel{Type: constant.ChannelTypeGemini, Status: common.ChannelStatusManuallyDisabled, Key: "disabled-key", BaseURL: &forbidden.URL}
	require.NoError(t, db.Create(&own).Error)
	require.NoError(t, db.Create(&other).Error)
	require.NoError(t, db.Create(&excluded).Error)
	require.NoError(t, db.Create(&disabled).Error)
	require.NoError(t, db.Create(&[]model.Ability{{Group: "default", Model: "public-alias", ChannelId: own.Id, Enabled: true}, {Group: "other", Model: "public-alias", ChannelId: other.Id, Enabled: true, Priority: common.GetPointer(int64(100))}}).Error)
	require.NoError(t, db.Create(&[]model.Ability{
		{Group: "default", Model: "public-alias", ChannelId: excluded.Id, Enabled: true, Priority: common.GetPointer(int64(100))},
		{Group: "default", Model: "public-alias", ChannelId: disabled.Id, Enabled: true, Priority: common.GetPointer(int64(100))},
	}).Error)
	for _, target := range []string{"", "public-alias", "private-model"} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest("GET", "/v1beta/models/"+target, nil)
		ctx.Params = gin.Params{{Key: "model", Value: target}}
		ctx.Set(string(constant.ContextKeyUserGroup), "default")
		ctx.Set(string(constant.ContextKeyTokenGroup), "default")
		ctx.Set(string(constant.ContextKeyTokenModelLimitEnabled), true)
		ctx.Set(string(constant.ContextKeyTokenModelLimit), map[string]bool{"public-alias": true})
		ListModels(ctx, constant.ChannelTypeGemini)
		if target == "private-model" {
			assert.Equal(t, http.StatusNotFound, recorder.Code)
			continue
		}
		require.Equal(t, http.StatusOK, recorder.Code)
		var payload map[string]interface{}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &payload))
		if target == "" {
			models := payload["models"].([]interface{})
			require.Len(t, models, 1)
			payload = models[0].(map[string]interface{})
		}
		assert.Equal(t, "models/public-alias", payload["name"])
		assert.Equal(t, "public-alias", payload["baseModelId"])
		assert.Equal(t, "public-alias", payload["displayName"])
		assert.Equal(t, false, payload["thinking"])
		assert.Equal(t, float64(8192), payload["inputTokenLimit"])
		assert.Equal(t, float64(65536), payload["outputTokenLimit"])
		assert.NotContains(t, payload, "supportedThinkingLevels")
		assert.NotContains(t, recorder.Body.String(), "own-key")
		assert.NotContains(t, recorder.Body.String(), "private-model")
	}
	assert.Equal(t, int32(1), upstreamCalls.Load())
	assert.Zero(t, forbiddenCalls.Load())
}
