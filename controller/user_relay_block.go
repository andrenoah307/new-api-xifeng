package controller

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

type userRelayBlockRequest struct {
	ExpiresAt int64  `json:"expires_at"`
	Reason    string `json:"reason"`
}

func parseRelayBlockTarget(c *gin.Context) (*model.User, bool) {
	userID, err := strconv.Atoi(c.Param("id"))
	if err != nil || userID <= 0 {
		common.ApiErrorI18n(c, i18n.MsgInvalidId)
		return nil, false
	}
	user, err := model.GetUserById(userID, false)
	if err != nil {
		common.ApiError(c, err)
		return nil, false
	}
	if user.Role == common.RoleRootUser {
		common.ApiErrorI18n(c, i18n.MsgUserCannotDisableRootUser)
		return nil, false
	}
	return user, true
}

func GetUserRelayBlock(c *gin.Context) {
	_, ok := parseRelayBlockTarget(c)
	if !ok {
		return
	}
	userID, _ := strconv.Atoi(c.Param("id"))
	block, err := service.GetUserRelayBlock(userID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, block)
}

func BlockUserRelay(c *gin.Context) {
	user, ok := parseRelayBlockTarget(c)
	if !ok {
		return
	}
	var request userRelayBlockRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.ExpiresAt <= time.Now().Unix() {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	request.Reason = strings.TrimSpace(request.Reason)
	if len(request.Reason) > 1000 {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if err := service.SetUserRelayBlock(user.Id, request.ExpiresAt); err != nil {
		if errors.Is(err, service.ErrRelayBlockStoreUnavailable) {
			common.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
		common.ApiError(c, err)
		return
	}
	recordUserRelayBlockAudit(c, user.Id, "user.relay_block", request.ExpiresAt, request.Reason)
	common.ApiSuccess(c, gin.H{"expires_at": request.ExpiresAt})
}

func UnblockUserRelay(c *gin.Context) {
	user, ok := parseRelayBlockTarget(c)
	if !ok {
		return
	}
	if err := service.ClearUserRelayBlock(user.Id); err != nil {
		if errors.Is(err, service.ErrRelayBlockStoreUnavailable) {
			common.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
		common.ApiError(c, err)
		return
	}
	recordUserRelayBlockAudit(c, user.Id, "user.relay_unblock", 0, "")
	common.ApiSuccess(c, nil)
}

func recordUserRelayBlockAudit(c *gin.Context, userID int, action string, expiresAt int64, reason string) {
	params := map[string]interface{}{
		"target_user_id": userID,
	}
	if expiresAt > 0 {
		params["expires_at"] = expiresAt
	}
	adminInfo := auditOperatorInfo(c)
	if reason != "" {
		adminInfo["reason"] = reason
	}
	model.RecordOperationAuditLog(c.GetInt("id"), auditContentEN(action, params), c.ClientIP(), action, params, adminInfo, nil)
	markAuditLogged(c)
}
