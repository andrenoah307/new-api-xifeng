package model

import (
	"net/url"

	"github.com/QuantumNous/new-api/common"
)

// PublicLog is the response allowlist. Never embed Log: new storage fields must
// not become public simply because they were added to the database model.
type PublicLog struct {
	Id               int    `json:"id"`
	UserId           int    `json:"user_id"`
	CreatedAt        int64  `json:"created_at"`
	Type             int    `json:"type"`
	Content          string `json:"content"`
	Username         string `json:"username"`
	TokenName        string `json:"token_name"`
	ModelName        string `json:"model_name"`
	Quota            int    `json:"quota"`
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	UseTime          int    `json:"use_time"`
	IsStream         bool   `json:"is_stream"`
	TokenId          int    `json:"token_id"`
	Group            string `json:"group"`
	Ip               string `json:"ip"`
	RequestId        string `json:"request_id,omitempty"`
	Other            string `json:"other"`
}

func PublicLogs(logs []*Log) []*PublicLog {
	result := make([]*PublicLog, 0, len(logs))
	for _, log := range logs {
		// Sanitize a copy so this public boundary is safe even for raw DB rows.
		copy := *log
		formatUserLogs([]*Log{&copy}, log.Id-1)
		log = &copy
		result = append(result, &PublicLog{
			Id: log.Id, UserId: log.UserId, CreatedAt: log.CreatedAt, Type: log.Type,
			Content: log.Content, Username: log.Username, TokenName: log.TokenName,
			ModelName: log.ModelName, Quota: log.Quota, PromptTokens: log.PromptTokens,
			CompletionTokens: log.CompletionTokens, UseTime: log.UseTime, IsStream: log.IsStream,
			TokenId: log.TokenId, Group: log.Group, Ip: log.Ip, RequestId: log.RequestId, Other: log.Other,
		})
	}
	return result
}

// Values are decoded JSON: numeric fields must be numbers, never arbitrary
// objects or strings. Unknown fields, including future diagnostics, fail closed.
func publicLogMetadata(source map[string]interface{}) map[string]interface{} {
	result := make(map[string]interface{})
	for _, key := range []string{
		"model_ratio", "group_ratio", "completion_ratio", "model_price", "user_group_ratio", "frt",
		"cache_tokens", "cache_write_tokens", "cache_ratio", "cache_creation_tokens", "cache_creation_ratio",
		"cache_creation_tokens_5m", "cache_creation_ratio_5m", "cache_creation_tokens_1h", "cache_creation_ratio_1h",
		"input_tokens_total", "reasoning_tokens", "thinking_budget", "status_code",
		"audio_input", "audio_output", "text_input", "text_output", "audio_ratio", "audio_completion_ratio",
		"image_ratio", "image_output", "web_search_call_count", "web_search_price", "file_search_call_count", "file_search_price",
		"audio_input_token_count", "audio_input_price", "image_generation_call_price", "fee_quota",
		"subscription_id", "subscription_plan_id", "subscription_pre_consumed", "subscription_post_delta",
		"subscription_consumed", "subscription_used", "subscription_total", "subscription_remain", "wallet_quota_deducted",
		"pre_consumed_quota", "actual_quota", "n", "seconds", "duration", "size", "quality", "resolution", "identity", "prompt_extend",
	} {
		if value, ok := source[key].(float64); ok {
			result[key] = value
		}
	}
	for _, key := range []string{"ws", "audio", "claude", "image", "web_search", "file_search", "audio_input_seperate_price", "image_generation_call", "is_task", "long_context_tier", "violation_fee"} {
		if value, ok := source[key].(bool); ok {
			result[key] = value
		}
	}
	for key, values := range map[string][]string{
		"reasoning_effort": {"none", "minimal", "low", "medium", "high", "xhigh", "max", "auto"},
		"thinking_type":    {"enabled", "disabled", "adaptive"},
		"usage_semantic":   {"anthropic", "openai", "gemini"},
		"billing_source":   {"wallet", "subscription"},
		"billing_mode":     {"tiered_expr"},
	} {
		value, ok := source[key].(string)
		if !ok {
			continue
		}
		for _, allowed := range values {
			if value == allowed {
				result[key] = value
				break
			}
		}
	}
	if op, ok := source["op"].(map[string]interface{}); ok {
		action, _ := op["action"].(string)
		switch action {
		case "user.quota_add", "user.quota_subtract", "user.quota_override", "user.passkey_register", "user.passkey_delete", "user.password_change", "user.login", "user.logout":
			publicOp := map[string]interface{}{"action": action}
			params := make(map[string]interface{})
			if raw, ok := op["params"].(map[string]interface{}); ok {
				for _, key := range []string{"quota", "from", "to"} {
					if value, ok := raw[key].(float64); ok {
						params[key] = value
					}
				}
			}
			if len(params) > 0 {
				publicOp["params"] = params
			}
			result["op"] = publicOp
		}
	}
	return result
}

// Task history exposes public result fields, not opaque provider payloads.
func PublicTaskLogs(tasks []*Task) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(tasks))
	for _, task := range tasks {
		failure := ""
		if task.FailReason != "" && task.Status != TaskStatusSuccess {
			failure = common.PublicErrorMessage(0, "")
		}
		resultURL := ""
		if task.Status == TaskStatusSuccess {
			candidate := task.GetResultURL()
			if parsed, err := url.Parse(candidate); err == nil && parsed.Host != "" && parsed.User == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") {
				resultURL = candidate
			}
		}
		result = append(result, map[string]interface{}{
			"id": task.ID, "created_at": task.CreatedAt, "updated_at": task.UpdatedAt,
			"task_id": task.TaskID, "platform": task.Platform, "user_id": task.UserId,
			"quota": task.Quota, "action": task.Action, "status": task.Status, "fail_reason": failure,
			"result_url": resultURL, "submit_time": task.SubmitTime, "start_time": task.StartTime,
			"finish_time": task.FinishTime, "progress": task.Progress,
			"properties": map[string]interface{}{"input": task.Properties.Input, "origin_model_name": task.Properties.OriginModelName},
		})
	}
	return result
}

func PublicMidjourneyLogs(tasks []*Midjourney) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(tasks))
	for _, task := range tasks {
		failure := ""
		if task.FailReason != "" {
			failure = common.PublicErrorMessage(0, "")
		}
		result = append(result, map[string]interface{}{
			"id": task.Id, "user_id": task.UserId, "code": task.Code, "mj_id": task.MjId,
			"action": task.Action, "prompt": task.Prompt, "prompt_en": task.PromptEn,
			"submit_time": task.SubmitTime, "start_time": task.StartTime, "finish_time": task.FinishTime,
			"image_url": task.ImageUrl, "video_url": task.VideoUrl,
			"status": task.Status, "progress": task.Progress, "fail_reason": failure, "quota": task.Quota,
		})
	}
	return result
}
