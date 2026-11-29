package controller

import (
	"context"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
)

func VerifyBotTopUp(c *gin.Context) {
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	tradeNo := query.Get("trade_no")
	if err != nil || len(query) != 1 || len(query["trade_no"]) != 1 || len(tradeNo) == 0 || len(tradeNo) > 255 || !utf8.ValidString(tradeNo) || strings.TrimSpace(tradeNo) != tradeNo || strings.ContainsFunc(tradeNo, unicode.IsControl) {
		logRootUnavailable(c, i18n.MsgInvalidParams)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	result, err := model.VerifyBotTopUp(ctx, tradeNo)
	if err != nil {
		logRootUnavailable(c, i18n.MsgDatabaseError)
		return
	}
	// Do not return an order result after the caller's credentials have been revoked.
	user, err := model.ValidateAccessToken(c.GetString("bot_system_token"))
	if err != nil {
		logRootUnavailable(c, i18n.MsgDatabaseError)
		return
	}
	if user == nil || user.Id != c.GetInt("id") || user.Role != common.RoleBotUser || user.Status != common.UserStatusEnabled || !authz.Can(user.Id, user.Role, authz.TopUpsVerify) {
		logRootUnavailable(c, i18n.MsgAuthInsufficientPrivilege)
		return
	}
	common.ApiSuccess(c, result)
}
