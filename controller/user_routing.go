package controller

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
)

func validTargetIDs(ids []int) bool {
	valid := len(ids) > 0 && len(ids) <= 200
	seen := make(map[int]bool)
	for _, id := range ids {
		if id <= 0 || seen[id] {
			valid = false
		}
		seen[id] = true
	}
	return valid
}

func BatchEnterpriseAttribute(c *gin.Context) {
	if c.GetInt("role") != common.RoleRootUser {
		common.ApiErrorI18n(c, i18n.MsgUserNoPermissionSameLevel)
		return
	}
	var req struct {
		Action string `json:"action"`
		IDs    []int  `json:"user_ids"`
	}
	if err := common.DecodeJson(http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10), &req); err != nil || !validTargetIDs(req.IDs) || (req.Action != "mark" && req.Action != "unmark") {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if err := model.SetEnterpriseAttribute(req.IDs, req.Action == "mark"); err != nil {
		common.SysError("enterprise attribute update: " + err.Error())
		common.ApiErrorI18n(c, i18n.MsgOperationFailed)
		return
	}
	model.RecordOperationAuditLog(c.GetInt("id"), "Updated user attributes", c.ClientIP(), "user_attribute_batch", nil, map[string]interface{}{"attribute": model.EnterpriseAttribute, "action": req.Action, "user_ids": req.IDs}, nil)
	common.SetContextKey(c, constant.ContextKeyAuditLogged, true)
	common.ApiSuccess(c, nil)
}

func BatchUserRouting(c *gin.Context) {
	role := c.GetInt("role")
	if role != common.RoleRootUser {
		common.ApiErrorI18n(c, i18n.MsgUserNoPermissionSameLevel)
		return
	}
	if c.Request.Method == http.MethodGet {
		rules, err := model.GetEnterpriseRoutingRules()
		if err != nil {
			common.ApiErrorI18n(c, i18n.MsgOperationFailed)
			return
		}
		common.ApiSuccess(c, rules)
		return
	}
	var req struct {
		Action string                  `json:"action"`
		IDs    []int                   `json:"user_ids"`
		Rules  []model.UserRoutingRule `json:"rules"`
	}
	if err := common.DecodeJson(http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10), &req); err != nil {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	valid := validTargetIDs(req.IDs)
	switch req.Action {
	case "enterprise":
		valid = len(req.IDs) == 0 && req.Rules != nil && validUserRoutingRules(req.Rules)
	case "apply":
		valid = valid && len(req.Rules) > 0 && validUserRoutingRules(req.Rules)
	case "clear":
		valid = valid && req.Rules == nil
	default:
		valid = false
	}
	if !valid {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if err := model.BatchUserRouting(req.IDs, req.Action, req.Rules, role); err != nil {
		common.SysError("batch routing update: " + err.Error())
		common.ApiErrorI18n(c, i18n.MsgOperationFailed)
		return
	}
	model.RecordOperationAuditLog(c.GetInt("id"), "Updated routing settings", c.ClientIP(), "user_routing_batch", nil, map[string]interface{}{"action": req.Action, "user_ids": req.IDs, "rules": req.Rules}, nil)
	common.SetContextKey(c, constant.ContextKeyAuditLogged, true)
	common.ApiSuccess(c, nil)
}

// UserRouting handles only the administrator routes, never self-service data.
func UserRouting(c *gin.Context) {
	if c.GetInt("role") != common.RoleRootUser {
		common.ApiErrorI18n(c, i18n.MsgUserNoPermissionSameLevel)
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	_, err = model.GetUserById(id, false)
	if err != nil {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if c.Request.Method == http.MethodGet {
		rules, err := model.GetUserRoutingRules(id)
		if err != nil {
			common.SysError("read user routing rules: " + err.Error())
			common.ApiErrorI18n(c, i18n.MsgOperationFailed)
			return
		}
		common.ApiSuccess(c, rules)
		return
	}
	var request struct {
		Rules *[]model.UserRoutingRule `json:"rules"`
	}
	if err := common.DecodeJson(http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10), &request); err != nil || request.Rules == nil || !validUserRoutingRules(*request.Rules) {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if err := model.SaveUserRoutingRules(id, *request.Rules); err != nil {
		common.SysError("save user routing rules: " + err.Error())
		common.ApiErrorI18n(c, i18n.MsgOperationFailed)
		return
	}
	model.RecordOperationAuditLog(c.GetInt("id"), "Updated user routing", c.ClientIP(), "user_routing_update", nil,
		map[string]interface{}{"target_user_id": id, "rules": *request.Rules}, nil)
	common.SetContextKey(c, constant.ContextKeyAuditLogged, true)
	common.ApiSuccess(c, nil)
}

func validUserRoutingRules(rules []model.UserRoutingRule) bool {
	if len(rules) > 32 {
		return false
	}
	groups := ratio_setting.GetGroupRatioCopy()
	seen := make(map[[2]string]bool)
	for i := range rules {
		rule := &rules[i]
		rule.SourceGroup = strings.TrimSpace(rule.SourceGroup)
		rule.TargetGroup = strings.TrimSpace(rule.TargetGroup)
		rule.Model = strings.TrimSpace(rule.Model)
		if rule.TargetGroup == "" || rule.TargetGroup == "auto" || rule.SourceGroup == "auto" || len(rule.Model) > 200 || len(rule.SourceGroup) > 64 || len(rule.TargetGroup) > 64 {
			return false
		}
		if _, ok := groups[rule.TargetGroup]; !ok {
			return false
		}
		if rule.SourceGroup != "" {
			if _, ok := groups[rule.SourceGroup]; !ok {
				return false
			}
		}
		key := [2]string{rule.SourceGroup, rule.Model}
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}
