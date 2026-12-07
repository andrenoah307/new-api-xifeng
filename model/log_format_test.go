package model

import (
	"context"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFormatUserLogsStripsQuotaSaturation verifies the admin-only quota
// saturation marker (nested under other.admin_info) is removed for non-admin
// log views, since formatUserLogs strips the whole admin_info object.
func TestFormatUserLogsStripsQuotaSaturation(t *testing.T) {
	other := common.MapToJsonStr(map[string]interface{}{
		"model_price": 0.004,
		"admin_info": map[string]interface{}{
			"quota_saturation": map[string]interface{}{
				"op":      "QuotaFromDecimal",
				"kind":    "overflow",
				"clamped": common.MaxQuota,
			},
			"zero_charge_guard": map[string]interface{}{
				"reason":            "empty_output",
				"prompt_tokens":     1601,
				"completion_tokens": 553250,
			},
		},
	})
	logs := []*Log{{Other: other}}

	formatUserLogs(logs, 0)

	parsed, err := common.StrToMap(logs[0].Other)
	require.NoError(t, err)
	_, hasAdminInfo := parsed["admin_info"]
	require.False(t, hasAdminInfo, "admin_info (and nested quota_saturation) must be stripped for non-admin views")
	// Non-admin billing fields remain visible.
	require.Contains(t, parsed, "model_price")
}

func TestFormatUserLogsProtectsOnlyAdminOperatorIP(t *testing.T) {
	tests := []struct {
		name        string
		log         *Log
		wantIP      string
		wantPresent []string
		wantAbsent  []string
		wantAction  string
	}{
		{
			name: "managed account event hides administrator IP",
			log: &Log{
				Type: LogTypeManage,
				Ip:   "198.51.100.10",
				Other: common.MapToJsonStr(map[string]interface{}{
					"admin_info": map[string]interface{}{"admin_id": 7},
					"audit_info": map[string]interface{}{"route": "/api/user/manage"},
					"op":         map[string]interface{}{"action": "user.quota_add"},
				}),
			},
			wantIP:      "",
			wantPresent: []string{"op"},
			wantAbsent:  []string{"admin_info", "audit_info"},
			wantAction:  "user.quota_add",
		},
		{
			name: "self-service security event retains user IP",
			log: &Log{
				Type: LogTypeManage,
				Ip:   "203.0.113.20",
				Other: common.MapToJsonStr(map[string]interface{}{
					"op": map[string]interface{}{"action": "user.passkey_register"},
				}),
			},
			wantIP:      "203.0.113.20",
			wantPresent: []string{"op"},
			wantAbsent:  []string{"admin_info", "audit_info"},
			wantAction:  "user.passkey_register",
		},
		{
			name: "ordinary consumption log remains unchanged",
			log: &Log{
				Type: LogTypeConsume,
				Ip:   "192.0.2.30",
				Other: common.MapToJsonStr(map[string]interface{}{
					"model_price": 0.004,
				}),
			},
			wantIP:      "192.0.2.30",
			wantPresent: []string{"model_price"},
			wantAbsent:  []string{"admin_info", "audit_info"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			logs := []*Log{test.log}
			formatUserLogs(logs, 0)

			assert.Equal(t, test.wantIP, logs[0].Ip)
			parsed, err := common.StrToMap(logs[0].Other)
			require.NoError(t, err)
			for _, key := range test.wantPresent {
				assert.Contains(t, parsed, key)
			}
			for _, key := range test.wantAbsent {
				assert.NotContains(t, parsed, key)
			}
			if test.wantAction != "" {
				op, ok := parsed["op"].(map[string]interface{})
				require.True(t, ok)
				assert.Equal(t, test.wantAction, op["action"])
			}
		})
	}
}

func TestFormatUserLogsRemovesChannelAndRiskControlSentinelsRecursively(t *testing.T) {
	logs := []*Log{{
		ChannelName: "stored-channel-name",
		ChannelId:   812,
		Other: common.MapToJsonStr(map[string]interface{}{
			"channel_name": "channel-name-sentinel",
			"channel_type": 987654321,
			"risk_control": map[string]interface{}{
				"token_decision": map[string]interface{}{
					"group": "risk-group-sentinel",
				},
			},
			"model_price": 0.004,
		}),
	}}

	formatUserLogs(logs, 0)

	parsed, err := common.StrToMap(logs[0].Other)
	require.NoError(t, err)
	var containsSentinel func(any) bool
	containsSentinel = func(value any) bool {
		switch current := value.(type) {
		case map[string]interface{}:
			for key, nested := range current {
				if key == "channel_name" || key == "channel_type" || key == "risk_control" {
					return true
				}
				if containsSentinel(nested) {
					return true
				}
			}
		case []interface{}:
			for _, nested := range current {
				if containsSentinel(nested) {
					return true
				}
			}
		case string:
			return current == "channel-name-sentinel" || current == "risk-group-sentinel"
		case float64:
			return current == 987654321
		}
		return false
	}

	assert.False(t, containsSentinel(parsed))
	assert.Equal(t, float64(0.004), parsed["model_price"])
	assert.Empty(t, logs[0].ChannelName)
	assert.Zero(t, logs[0].ChannelId)
}

func TestUserLogChannelRedaction(t *testing.T) {
	for _, other := range []string{
		`{"channel":812,"channel_id":812,"channelName":"private","use_channel":[812,813],"nested":[{"ChannelID":813,"admin_info":{"secret":true},"routing_observation":{"events":["private"]}}],"cache_tokens":42,"model_ratio":1.5,"unknown":"private"}`,
		`{"nested":{"channel_affinity":{"key_fp":"private"},"risk_control":{"private":true},"audit_info":{"private":true},"stream_status":{"private":true}}}`,
		`invalid json`, ``, `null`,
	} {
		t.Run(other, func(t *testing.T) {
			rows := []*Log{{ChannelId: 812, ChannelName: "private", Other: other, Quota: 123, PromptTokens: 456}}
			formatUserLogs(rows, 0)
			encoded, err := common.Marshal(PublicLogs(rows)[0])
			require.NoError(t, err)
			var public map[string]interface{}
			require.NoError(t, common.Unmarshal(encoded, &public))
			assert.NotContains(t, public, "channel")
			assert.NotContains(t, public, "channel_name")
			for _, secret := range []string{"channel", "Channel", "private", "admin_info", "routing_observation", "audit_info", "risk_control", "stream_status"} {
				assert.NotContains(t, rows[0].Other, secret)
			}
			assert.Equal(t, 123, rows[0].Quota)
			assert.Equal(t, 456, rows[0].PromptTokens)
			if len(other) > 0 && other[0] == '{' {
				var metadata map[string]interface{}
				require.NoError(t, common.UnmarshalJsonStr(rows[0].Other, &metadata))
				if strings.Contains(other, "model_ratio") {
					assert.Equal(t, 1.5, metadata["model_ratio"])
					assert.Contains(t, rows[0].Other, `"cache_tokens":42`)
				}
			}
		})
	}
}

func TestUserMidjourneyLogsHideChannel(t *testing.T) {
	require.NoError(t, DB.AutoMigrate(&Midjourney{}))
	row := &Midjourney{UserId: 987652, ChannelId: 812, MjId: "channel-redaction-test"}
	require.NoError(t, DB.Create(row).Error)
	t.Cleanup(func() { _ = DB.Delete(&Midjourney{}, row.Id).Error })
	rows := GetAllUserTask(row.UserId, 0, 10, TaskQueryParams{})
	require.Len(t, rows, 1)
	encoded, err := common.Marshal(rows[0])
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), `"channel_id"`)
	var stored Midjourney
	require.NoError(t, DB.First(&stored, row.Id).Error)
	assert.Equal(t, 812, stored.ChannelId)
}

func TestUserLogMetadataWhitelistRejectsUnknownAndWrongTypes(t *testing.T) {
	rows := []*Log{{Other: `{"cache_tokens":{"channel_id":812},"model_ratio":"private","unknown":"private","reasoning_effort":{"secret":true},"op":{"action":"user.quota_add","unknown":"private","params":{"channel_id":812}},"upstream_model_name":"private","request_conversion":["private"],"expr_b64":"private"}`}}
	formatUserLogs(rows, 0)
	assert.JSONEq(t, `{"op":{"action":"user.quota_add"}}`, rows[0].Other)
}

func TestUserLogMetadataWhitelistKeepsBillingAndReasoning(t *testing.T) {
	const metadata = `{"cache_tokens":42,"cache_creation_tokens":30,"cache_creation_tokens_5m":20,"cache_creation_tokens_1h":10,"cache_ratio":0.1,"cache_creation_ratio":1.25,"cache_creation_ratio_1h":2,"model_ratio":1.5,"completion_ratio":5,"group_ratio":1.6,"reasoning_effort":"high","thinking_budget":1024,"reasoning_tokens":18,"billing_source":"subscription","subscription_consumed":123,"subscription_remain":456,"seconds":6,"n":2,"image":true,"claude":true}`
	rows := []*Log{{Other: metadata}}
	formatUserLogs(rows, 0)
	assert.JSONEq(t, metadata, rows[0].Other)
}

func TestPublicLogsSanitizesRawRowsWithoutMutation(t *testing.T) {
	row := &Log{Id: 17, Type: LogTypeError, ChannelId: 812, UpstreamRequestId: "private", Content: "status_code=400, private upstream diagnostic", Other: `{"unknown":"private","admin_info":{"channel":812}}`}
	public := PublicLogs([]*Log{row})
	require.Len(t, public, 1)
	assert.Equal(t, 17, public[0].Id)
	assert.Equal(t, common.PublicErrorMessage(400, ""), public[0].Content)
	encoded, err := common.Marshal(public)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "private")
	assert.NotContains(t, string(encoded), "channel")
	assert.Equal(t, 812, row.ChannelId)
	assert.Contains(t, row.Content, "private")
	formatUserLogs([]*Log{row}, 16)
	assert.Equal(t, public, PublicLogs([]*Log{row}), "public projection must be idempotent")
}

func TestPublicTaskLogWhitelists(t *testing.T) {
	task := &Task{TaskID: "public-task", ChannelId: 812, FailReason: "private channel diagnostic", Properties: Properties{Input: "public prompt", UpstreamModelName: "private", OriginModelName: "public-model"}}
	mj := &Midjourney{MjId: "public-mj", ChannelId: 812, FailReason: "private", Properties: `{"channel":812}`, Buttons: `{"private":true}`, Prompt: "public prompt"}
	for _, projection := range []interface{}{PublicTaskLogs([]*Task{task}), PublicMidjourneyLogs([]*Midjourney{mj})} {
		encoded, err := common.Marshal(projection)
		require.NoError(t, err)
		assert.NotContains(t, string(encoded), "private")
		assert.NotContains(t, string(encoded), "channel")
		assert.Contains(t, string(encoded), "public prompt")
	}
	assert.Equal(t, 812, task.ChannelId)
	assert.Equal(t, 812, mj.ChannelId)
	task.Status = TaskStatusSuccess
	task.FailReason = "https://example.com/result.mp4"
	assert.Equal(t, task.FailReason, PublicTaskLogs([]*Task{task})[0]["result_url"])
	assert.Empty(t, PublicTaskLogs([]*Task{task})[0]["fail_reason"])
}

func TestPublicLogsNeverExposeRetryOrErrorDiagnostics(t *testing.T) {
	for _, kind := range []int{LogTypeConsume, LogTypeError, LogTypeRefund, LogTypeManage, LogTypeSystem, LogTypeTopup, LogTypeLogin} {
		row := &Log{Type: kind, Content: "retry channel=812 -> channel=813; private upstream failure", RequestId: "local-request",
			Other: `{"status_code":503,"retry_count":2,"attempts":[{"channel_id":812}],"error":{"message":"private"},"error_code":{"channel":813},"cache_tokens":42,"fee_quota":123}`}
		public := PublicLogs([]*Log{row})
		encoded, err := common.Marshal(public)
		require.NoError(t, err)
		for _, forbidden := range []string{"retry", "attempts", "channel", "private", "error_code"} {
			assert.NotContains(t, string(encoded), forbidden)
		}
		if kind == LogTypeError {
			assert.Equal(t, common.PublicErrorMessage(503, row.RequestId), public[0].Content)
		} else {
			assert.Empty(t, public[0].Content)
		}
		assert.Contains(t, row.Content, "private", "admin diagnostics must stay unchanged")
	}
}

func TestUserLogQueriesHideChannelsAndPreserveStoredDiagnostics(t *testing.T) {
	const userID, tokenID = 987653, 987653
	row := &Log{UserId: userID, TokenId: tokenID, Type: LogTypeConsume, CreatedAt: 100, ChannelId: 812, Other: `{"nested":{"channel_id":812},"cache_tokens":42}`, Quota: 123}
	require.NoError(t, LOG_DB.Create(row).Error)
	t.Cleanup(func() { _ = LOG_DB.Delete(&Log{}, row.Id).Error })
	self, _, err := GetUserLogs(context.Background(), userID, 0, 0, 0, "", "", 0, 10, "", "", "", 0)
	require.NoError(t, err)
	token, err := GetLogByTokenId(tokenID)
	require.NoError(t, err)
	var exported []*Log
	require.NoError(t, ExportUserLogs(context.Background(), userID, 0, 0, 0, "", "", "", "", "", func(rows []*Log) error { exported = append(exported, rows...); return nil }))
	for _, rows := range [][]*Log{self, token, exported} {
		require.Len(t, rows, 1)
		assert.Zero(t, rows[0].ChannelId)
		assert.NotContains(t, rows[0].Other, "channel")
		assert.Contains(t, rows[0].Other, `"cache_tokens":42`)
	}
	admin, _, err := GetAllLogs(context.Background(), 0, 0, 0, "", "", "", 0, 10, 812, "", "", "", 0)
	require.NoError(t, err)
	require.NotEmpty(t, admin)
	assert.Equal(t, 812, admin[0].ChannelId)
	var stored Log
	require.NoError(t, LOG_DB.First(&stored, row.Id).Error)
	assert.Equal(t, row.ChannelId, stored.ChannelId)
	assert.Equal(t, row.Other, stored.Other)
}
