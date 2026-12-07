package controller

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
)

func parseCachedLogTotal(value string) int64 {
	cachedTotal, err := strconv.ParseInt(value, 10, 64)
	if err != nil || cachedTotal < 0 || cachedTotal > math.MaxInt32 {
		return 0
	}
	return cachedTotal
}

func configuredLogQueryTimeout() time.Duration {
	return time.Duration(common.GetEnvOrDefault("LOG_QUERY_TIMEOUT", 30)) * time.Second
}

func newLogQueryContext(parent context.Context) (context.Context, context.CancelFunc) {
	timeout := configuredLogQueryTimeout()
	if timeout <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, timeout)
}

func handleLogQueryError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"success": false,
			"message": common.TranslateMessage(c, i18n.MsgLogQueryTimeout),
		})
	case errors.Is(err, context.Canceled):
		return
	default:
		common.ApiError(c, err)
	}
}

func GetAllLogs(c *gin.Context) {
	pageInfo := common.GetPageQuery(c)
	root := c.GetInt("role") == common.RoleRootUser
	if root {
		if !authorizeLogRoot(c) {
			return
		}
		pageInfo = common.GetPageQueryWithLimit(c, rootLogPageSize())
		if pageInfo.Page < 1 || pageInfo.Page > math.MaxInt/pageInfo.PageSize {
			logRootUnavailable(c, i18n.MsgInvalidParams)
			return
		}
	}
	logType, _ := strconv.Atoi(c.Query("type"))
	startTimestamp, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	username := c.Query("username")
	tokenName := c.Query("token_name")
	modelName := c.Query("model_name")
	channel, _ := strconv.Atoi(c.Query("channel"))
	group := c.Query("group")
	requestId := c.Query("request_id")
	upstreamRequestId := c.Query("upstream_request_id")
	if startTimestamp == 0 && requestId == "" {
		startTimestamp = time.Now().AddDate(0, 0, -30).Unix()
	}
	cachedTotal := parseCachedLogTotal(c.Query("total_count"))
	ctx, cancel := newLogQueryContext(c.Request.Context())
	defer cancel()
	if c.Query("pagination") == "cursor" || c.Query("cursor") != "" || (root && c.Query("count") == "false" && common.UsingLogDatabase(common.DatabaseTypeClickHouse)) {
		if pageInfo.Page != 1 || c.Query("before_id") != "" || !common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			logRootUnavailable(c, i18n.MsgInvalidParams)
			return
		}
		page, err := model.GetAllLogsCursor(ctx, logType, startTimestamp, endTimestamp, modelName, username, tokenName, pageInfo.PageSize, channel, group, requestId, upstreamRequestId, c.Query("cursor"))
		if err != nil {
			if errors.Is(err, model.ErrInvalidLogCursor) {
				logRootUnavailable(c, i18n.MsgInvalidParams)
			} else if ctx.Err() != nil {
				handleLogQueryError(c, ctx.Err())
			} else {
				logRootUnavailable(c, i18n.MsgDatabaseError)
			}
			return
		}
		if root && !authorizeLogRoot(c) {
			return
		}
		model.FilterLogCosts(page.Items, root)
		common.ApiSuccess(c, gin.H{"page": 1, "page_size": pageInfo.PageSize, "total": -1, "items": page.Items, "has_more": page.HasMore, "next_cursor": page.NextCursor})
		return
	}
	if root && (c.Query("count") == "false" || c.Query("before_id") != "") {
		beforeID, parseErr := strconv.ParseInt(c.DefaultQuery("before_id", "0"), 10, 64)
		if parseErr != nil || beforeID < 0 || pageInfo.Page != 1 || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			logRootUnavailable(c, i18n.MsgInvalidParams)
			return
		}
		logs, hasMore, err := model.GetAllLogsBatch(ctx, logType, startTimestamp, endTimestamp, modelName, username, tokenName, pageInfo.PageSize, channel, group, requestId, upstreamRequestId, beforeID)
		if err != nil {
			handleLogQueryError(c, err)
			return
		}
		if !authorizeLogRoot(c) {
			return
		}
		nextID := int64(0)
		if hasMore && len(logs) > 0 {
			nextID = int64(logs[len(logs)-1].Id)
		}
		common.ApiSuccess(c, gin.H{"page": 1, "page_size": pageInfo.PageSize, "total": -1, "items": logs, "has_more": hasMore, "next_before_id": strconv.FormatInt(nextID, 10)})
		return
	}
	logs, total, err := model.GetAllLogs(ctx, logType, startTimestamp, endTimestamp, modelName, username, tokenName, pageInfo.GetStartIdx(), pageInfo.GetPageSize(), channel, group, requestId, upstreamRequestId, cachedTotal)
	if err != nil {
		handleLogQueryError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	if root && !authorizeLogRoot(c) {
		return
	}
	model.FilterLogCosts(logs, root)
	pageInfo.SetItems(logs)
	common.ApiSuccess(c, pageInfo)
	return
}

func GetUserLogs(c *gin.Context) {
	pageInfo := common.GetPageQuery(c)
	userId := c.GetInt("id")
	logType, _ := strconv.Atoi(c.Query("type"))
	startTimestamp, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	tokenName := c.Query("token_name")
	modelName := c.Query("model_name")
	group := c.Query("group")
	requestId := c.Query("request_id")
	upstreamRequestId := c.Query("upstream_request_id")
	if startTimestamp == 0 && requestId == "" {
		startTimestamp = time.Now().AddDate(0, 0, -30).Unix()
	}
	cachedTotal := parseCachedLogTotal(c.Query("total_count"))
	ctx, cancel := newLogQueryContext(c.Request.Context())
	defer cancel()
	if c.Query("pagination") == "cursor" || c.Query("cursor") != "" {
		if pageInfo.Page != 1 || c.Query("before_id") != "" || !common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			logRootUnavailable(c, i18n.MsgInvalidParams)
			return
		}
		page, err := model.GetUserLogsCursor(ctx, userId, logType, startTimestamp, endTimestamp, modelName, tokenName, pageInfo.PageSize, group, requestId, upstreamRequestId, c.Query("cursor"))
		if err != nil {
			if errors.Is(err, model.ErrInvalidLogCursor) {
				logRootUnavailable(c, i18n.MsgInvalidParams)
			} else if ctx.Err() != nil {
				handleLogQueryError(c, ctx.Err())
			} else {
				logRootUnavailable(c, i18n.MsgDatabaseError)
			}
			return
		}
		common.ApiSuccess(c, gin.H{"page": 1, "page_size": pageInfo.PageSize, "total": -1, "items": model.PublicLogs(page.Items), "has_more": page.HasMore, "next_cursor": page.NextCursor})
		return
	}
	logs, total, err := model.GetUserLogs(ctx, userId, logType, startTimestamp, endTimestamp, modelName, tokenName, pageInfo.GetStartIdx(), pageInfo.GetPageSize(), group, requestId, upstreamRequestId, cachedTotal)
	if err != nil {
		handleLogQueryError(c, err)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(model.PublicLogs(logs))
	common.ApiSuccess(c, pageInfo)
	return
}

// Deprecated: SearchAllLogs 已废弃，前端未使用该接口。
func SearchAllLogs(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"success": false,
		"message": "该接口已废弃",
	})
}

// Deprecated: SearchUserLogs 已废弃，前端未使用该接口。
func SearchUserLogs(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"success": false,
		"message": "该接口已废弃",
	})
}

func GetLogByKey(c *gin.Context) {
	tokenId := c.GetInt("token_id")
	if tokenId == 0 {
		c.JSON(200, gin.H{
			"success": false,
			"message": "无效的令牌",
		})
		return
	}
	logs, err := model.GetLogByTokenId(tokenId)
	if err != nil {
		c.JSON(200, gin.H{
			"success": false,
			"message": err.Error(),
		})
		return
	}
	c.JSON(200, gin.H{
		"success": true,
		"message": "",
		"data":    model.PublicLogs(logs),
	})
}

func GetLogsStat(c *gin.Context) {
	logType, _ := strconv.Atoi(c.Query("type"))
	startTimestamp, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	if startTimestamp == 0 {
		startTimestamp = time.Now().AddDate(0, 0, -30).Unix()
	}
	tokenName := c.Query("token_name")
	username := c.Query("username")
	modelName := c.Query("model_name")
	channel, _ := strconv.Atoi(c.Query("channel"))
	group := c.Query("group")
	requestId := c.Query("request_id")
	upstreamRequestId := c.Query("upstream_request_id")
	ctx, cancel := newLogQueryContext(c.Request.Context())
	defer cancel()
	stat, err := model.SumUsedQuota(ctx, 0, logType, startTimestamp, endTimestamp, modelName, username, tokenName, channel, group, requestId, upstreamRequestId)
	if err != nil {
		handleLogQueryError(c, err)
		return
	}
	//tokenNum := model.SumUsedToken(logType, startTimestamp, endTimestamp, modelName, username, "")
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"quota": stat.Quota,
			"rpm":   stat.Rpm,
			"tpm":   stat.Tpm,
		},
	})
	return
}

func GetLogsSelfStat(c *gin.Context) {
	userId := c.GetInt("id")
	logType, _ := strconv.Atoi(c.Query("type"))
	startTimestamp, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	if startTimestamp == 0 {
		startTimestamp = time.Now().AddDate(0, 0, -30).Unix()
	}
	tokenName := c.Query("token_name")
	modelName := c.Query("model_name")
	channel, _ := strconv.Atoi(c.Query("channel"))
	group := c.Query("group")
	requestId := c.Query("request_id")
	upstreamRequestId := c.Query("upstream_request_id")
	ctx, cancel := newLogQueryContext(c.Request.Context())
	defer cancel()
	quotaNum, err := model.SumUsedQuota(ctx, userId, logType, startTimestamp, endTimestamp, modelName, "", tokenName, channel, group, requestId, upstreamRequestId)
	if err != nil {
		handleLogQueryError(c, err)
		return
	}
	//tokenNum := model.SumUsedToken(logType, startTimestamp, endTimestamp, modelName, username, tokenName)
	c.JSON(200, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"quota": quotaNum.Quota,
			"rpm":   quotaNum.Rpm,
			"tpm":   quotaNum.Tpm,
			//"token": tokenNum,
		},
	})
	return
}

// DeleteHistoryLogs is the legacy synchronous log cleanup endpoint (DELETE /api/log/).
// It deletes directly instead of going through the async system task. It is kept only
// for the classic frontend; the default frontend uses POST /api/system-task/log-cleanup.
// TODO: remove this handler (and its route) once the classic frontend is removed.
func DeleteHistoryLogs(c *gin.Context) {
	targetTimestamp, _ := strconv.ParseInt(c.Query("target_timestamp"), 10, 64)
	if targetTimestamp == 0 {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "target timestamp is required",
		})
		return
	}
	count, err := model.DeleteOldLog(c.Request.Context(), targetTimestamp, 100)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    count,
	})
	return
}

func formatQuotaAsDollar(quota int) string {
	dollars := float64(quota) / common.QuotaPerUnit
	return fmt.Sprintf("%.6f", dollars)
}

func validateExportTimeRange(c *gin.Context) (startTimestamp, endTimestamp int64, ok bool) {
	startTimestamp, _ = strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	endTimestamp, _ = strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	if startTimestamp <= 0 || endTimestamp <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "导出必须指定起止时间"})
		return 0, 0, false
	}
	if startTimestamp > endTimestamp {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "导出起始时间不能晚于结束时间"})
		return 0, 0, false
	}
	return startTimestamp, endTimestamp, true
}

func ExportAllLogsCsv(c *gin.Context) {
	logType, _ := strconv.Atoi(c.Query("type"))
	startTimestamp, endTimestamp, ok := validateExportTimeRange(c)
	if !ok {
		return
	}
	username := c.Query("username")
	tokenName := c.Query("token_name")
	modelName := c.Query("model_name")
	channel, _ := strconv.Atoi(c.Query("channel"))
	group := c.Query("group")
	requestId := c.Query("request_id")
	upstreamRequestId := c.Query("upstream_request_id")

	headers := []string{"时间", "类型", "用户名", "令牌名称", "模型名称", "花费", "提示词tokens", "补全tokens", "缓存读取tokens", "缓存写入tokens", "请求耗时ms", "渠道ID", "渠道名称", "分组", "请求ID", "IP", "详情"}
	exportCsvWithHeartbeat(c, headers, func(ctx context.Context, writer *csv.Writer) error {
		return model.ExportAllLogs(ctx, logType, startTimestamp, endTimestamp, modelName, username, tokenName, channel, group, requestId, upstreamRequestId, func(logs []*model.Log) error {
			for _, log := range logs {
				cacheRead, cacheWrite := log.CacheTokenCounts()
				record := []string{
					time.Unix(log.CreatedAt, 0).Format("2006-01-02 15:04:05"),
					model.LogTypeLabel(log.Type),
					log.Username,
					log.TokenName,
					log.ModelName,
					formatQuotaAsDollar(log.Quota),
					strconv.Itoa(log.PromptTokens),
					strconv.Itoa(log.CompletionTokens),
					strconv.FormatInt(cacheRead, 10),
					strconv.FormatInt(cacheWrite, 10),
					strconv.Itoa(log.UseTime),
					strconv.Itoa(log.ChannelId),
					log.ChannelName,
					log.Group,
					log.RequestId,
					log.Ip,
					log.Content,
				}
				if err := writer.Write(record); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

func ExportUserLogsCsv(c *gin.Context) {
	userId := c.GetInt("id")
	logType, _ := strconv.Atoi(c.Query("type"))
	startTimestamp, endTimestamp, ok := validateExportTimeRange(c)
	if !ok {
		return
	}
	if endTimestamp-startTimestamp > 31*86400 {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "message": "导出时间范围不能超过一个月"})
		return
	}
	tokenName := c.Query("token_name")
	modelName := c.Query("model_name")
	group := c.Query("group")
	requestId := c.Query("request_id")
	upstreamRequestId := c.Query("upstream_request_id")

	headers := []string{"时间", "类型", "令牌名称", "模型名称", "花费", "提示词tokens", "补全tokens", "缓存读取tokens", "缓存写入tokens", "请求耗时ms", "分组", "请求ID", "详情"}
	exportCsvWithHeartbeat(c, headers, func(ctx context.Context, writer *csv.Writer) error {
		return model.ExportUserLogs(ctx, userId, logType, startTimestamp, endTimestamp, modelName, tokenName, group, requestId, upstreamRequestId, func(logs []*model.Log) error {
			for _, log := range logs {
				cacheRead, cacheWrite := log.CacheTokenCounts()
				record := []string{
					time.Unix(log.CreatedAt, 0).Format("2006-01-02 15:04:05"),
					model.LogTypeLabel(log.Type),
					log.TokenName,
					log.ModelName,
					formatQuotaAsDollar(log.Quota),
					strconv.Itoa(log.PromptTokens),
					strconv.Itoa(log.CompletionTokens),
					strconv.FormatInt(cacheRead, 10),
					strconv.FormatInt(cacheWrite, 10),
					strconv.Itoa(log.UseTime),
					log.Group,
					log.RequestId,
					log.Content,
				}
				if err := writer.Write(record); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

func exportCsvWithHeartbeat(c *gin.Context, headers []string, writeFn func(ctx context.Context, writer *csv.Writer) error) {
	filename := fmt.Sprintf("logs_%s.csv", time.Now().Format("20060102_150405"))
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filename))
	c.Header("Transfer-Encoding", "chunked")
	c.Header("X-Accel-Buffering", "no")
	c.Header("Cache-Control", "no-cache")

	writer := csv.NewWriter(c.Writer)
	c.Writer.Write([]byte{0xEF, 0xBB, 0xBF})
	writer.Write(headers)
	writer.Flush()
	c.Writer.Flush()

	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()

	var mu sync.Mutex
	go func() {
		ticker := time.NewTicker(8 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				mu.Lock()
				if f, ok := c.Writer.(http.Flusher); ok {
					f.Flush()
				}
				mu.Unlock()
			case <-ctx.Done():
				return
			}
		}
	}()

	err := writeFn(ctx, writer)
	cancel()

	mu.Lock()
	writer.Flush()
	c.Writer.Flush()
	mu.Unlock()

	if err != nil && c.Request.Context().Err() == nil {
		common.SysError("export logs failed: " + err.Error())
	}
}
