package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	realtimemetrics "github.com/QuantumNous/new-api/pkg/realtime_metrics"
	"github.com/QuantumNous/new-api/relay"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/channel_limiter"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/types"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/samber/lo"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func shouldRecordChannelError(err *types.NewAPIError) bool {
	return err != nil && !err.IsSkipRetry()
}

func shouldRecordTaskChannelError(err *dto.TaskError) bool {
	return err != nil && !err.LocalError
}

func relayHandler(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	var err *types.NewAPIError
	switch info.RelayMode {
	case relayconstant.RelayModeImagesGenerations, relayconstant.RelayModeImagesEdits:
		err = relay.ImageHelper(c, info)
	case relayconstant.RelayModeAudioSpeech:
		fallthrough
	case relayconstant.RelayModeAudioTranslation:
		fallthrough
	case relayconstant.RelayModeAudioTranscription:
		err = relay.AudioHelper(c, info)
	case relayconstant.RelayModeRerank:
		err = relay.RerankHelper(c, info)
	case relayconstant.RelayModeEmbeddings:
		err = relay.EmbeddingHelper(c, info)
	case relayconstant.RelayModeResponses, relayconstant.RelayModeResponsesCompact:
		err = relay.ResponsesHelper(c, info)
	default:
		err = relay.TextHelper(c, info)
	}
	return err
}

func geminiRelayHandler(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	var err *types.NewAPIError
	if strings.Contains(c.Request.URL.Path, "embed") {
		err = relay.GeminiEmbeddingHandler(c, info)
	} else {
		err = relay.GeminiHelper(c, info)
	}
	return err
}

// relayAttempt runs one upstream attempt and converts a panic into a
// *types.NewAPIError.
//
// Without it a panic unwinds straight past `newAPIError = relayHandler(...)`,
// so the caller's refund defer — which fires only on `newAPIError != nil` —
// sees nil and the already pre-consumed quota is never returned. The outer
// middleware.RelayPanicRecover then writes a 500 and the user is silently
// charged for a request that produced nothing, with no logs row to show for it.
// This is the same class of defect as the skip path recorded in pitfall #168.
func relayAttempt(c *gin.Context, info *relaycommon.RelayInfo, handler func(*gin.Context, *relaycommon.RelayInfo) *types.NewAPIError) (apiErr *types.NewAPIError) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		if info != nil && info.RefundLiability != nil {
			info.RefundLiability.Failed.Store(true)
		}
		logger.LogError(c, fmt.Sprintf("relay panic recovered: %v\n%s", r, string(debug.Stack())))
		apiErr = types.NewErrorWithStatusCode(
			fmt.Errorf("relay panic: %v", r),
			types.ErrorCodeRelayPanic,
			http.StatusInternalServerError,
			types.ErrOptionWithSkipRetry(),
		)
	}()
	return handler(c, info)
}

func Relay(c *gin.Context, relayFormat types.RelayFormat) {

	requestId := c.GetString(common.RequestIdKey)
	//group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	//originalModel := common.GetContextKeyString(c, constant.ContextKeyOriginalModel)

	var (
		newAPIError *types.NewAPIError
		ws          *websocket.Conn
	)
	defer func() {
		outcome := "relay_returned"
		if newAPIError != nil {
			outcome = "relay_error"
		}
		service.ObserveRoutingOutcome(c, outcome)
	}()

	if relayFormat == types.RelayFormatOpenAIRealtime {
		var err error
		ws, err = upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			helper.WssError(c, ws, types.NewError(err, types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry()).ToPublicOpenAIError(c.GetString(common.RequestIdKey)))
			return
		}
		defer ws.Close()
	}

	defer func() {
		if newAPIError != nil {
			errMsg := newAPIError.Error()
			// 移除上游响应的 Request ID（strip_request_id）开启时：仅移除上游链路带入的
			// (request id: ...)，不触碰 request_ori_id / traceid；随后无论开关都补上本站 request id。
			if channelSetting, ok := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting); ok && channelSetting.StripRequestId {
				errMsg = common.StripLocalRequestId(errMsg)
			}
			if newAPIError.GetErrorCode() != types.ErrorCodeRequestContentBlocked {
				logger.LogError(c, fmt.Sprintf("relay error: %s", common.LocalLogPreview(errMsg)))
			}
			newAPIError.SetMessage(common.MessageWithRequestId(errMsg, requestId))
			// A panic can surface after the response is already committed (SSE
			// mid-stream). Appending a JSON error body there corrupts the stream
			// the client is still reading, so skip the body — the refund and the
			// consume log still run via the defers above. Scoped to panics so no
			// existing error path changes shape.
			if newAPIError.GetErrorCode() == types.ErrorCodeRelayPanic &&
				relayFormat != types.RelayFormatOpenAIRealtime &&
				c.Writer.Written() {
				return
			}
			// Replace only the outbound projection, after retry, logs and settlement.
			if service.RequestUserRoute(c) != nil && (newAPIError.GetErrorType() != types.ErrorTypeNewAPIError || newAPIError.StatusCode >= 500) {
				newAPIError = types.NewErrorWithStatusCode(errors.New(common.PublicErrorMessage(newAPIError.StatusCode, requestId)), types.ErrorCodeBadResponseStatusCode, newAPIError.StatusCode)
			}
			switch relayFormat {
			case types.RelayFormatOpenAIRealtime:
				helper.WssError(c, ws, newAPIError.ToPublicOpenAIError(requestId))
			case types.RelayFormatClaude:
				c.JSON(newAPIError.StatusCode, gin.H{
					"type":  "error",
					"error": newAPIError.ToPublicClaudeError(requestId),
				})
			default:
				c.JSON(newAPIError.StatusCode, gin.H{
					"error": newAPIError.ToPublicOpenAIError(requestId),
				})
			}
		}
	}()

	request, err := helper.GetAndValidateRequest(c, relayFormat)
	if err != nil {
		// Map "request body too large" to 413 so clients can handle it correctly
		if common.IsRequestBodyTooLargeError(err) || errors.Is(err, common.ErrRequestBodyTooLarge) {
			newAPIError = types.NewErrorWithStatusCode(err, types.ErrorCodeReadRequestBodyFailed, http.StatusRequestEntityTooLarge, types.ErrOptionWithSkipRetry())
		} else {
			newAPIError = types.NewError(err, types.ErrorCodeInvalidRequest, types.ErrOptionWithStatusCode(http.StatusBadRequest), types.ErrOptionWithSkipRetry())
		}
		return
	}

	service.ObserveRoutingRequest(c, request)
	relayInfo, err := relaycommon.GenRelayInfo(c, relayFormat, request, ws)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeGenRelayInfoFailed)
		return
	}
	// Registered as a defer rather than written at the tail of the function: the
	// success path returns from inside the retry loop below, so a tail-position
	// hook would only ever see failures.
	defer func() { recordRelayOutcome(relayInfo, newAPIError) }()
	c.Set("risk_audit", relayInfo.RiskAudit)
	if riskErr := service.RiskControlBeforeRelay(c, relayInfo); riskErr != nil {
		newAPIError = riskErr
		c.Set("risk_audit", relayInfo.RiskAudit)
		service.RecordRiskBlockedAccess(c, relayInfo, service.GetBlockingDecisionFromAudit(relayInfo.RiskAudit))
		return
	}
	// meta is hoisted above the defer so the moderation hook can reference it.
	var meta *types.TokenCountMeta
	defer func() {
		c.Set("risk_audit", relayInfo.RiskAudit)
		service.RiskControlAfterRelay(c, relayInfo, newAPIError)
		// Async OpenAI moderation scoring; never blocks the relay path.
		// Failed-upstream requests (no client output) are filtered inside
		// EnqueueModerationFromRelay via the relay error.
		service.EnqueueModerationFromRelay(c, relayInfo, meta, newAPIError)
	}()

	needSensitiveCheck := setting.ShouldCheckPromptSensitive()
	needCountToken := constant.CountToken
	requestBlacklistSnapshot := setting.GetRequestBlacklistSnapshot()
	needRequestBlacklistCheck := requestBlacklistSnapshot.ShouldInspectGroup(relayInfo.UsingGroup)
	// Avoid building huge CombineText (strings.Join) when token counting and sensitive check are both disabled.
	if needSensitiveCheck || needCountToken || needRequestBlacklistCheck {
		meta = request.GetTokenCountMeta()
	} else {
		meta = fastTokenCountMetaForPricing(request)
	}

	if needSensitiveCheck && meta != nil {
		contains, words := service.CheckSensitiveText(meta.CombineText)
		if contains {
			logger.LogWarn(c, fmt.Sprintf("user sensitive words detected: %s", strings.Join(words, ", ")))
			newAPIError = types.NewError(err, types.ErrorCodeSensitiveWordsDetected)
			return
		}
	}
	if needRequestBlacklistCheck && meta != nil {
		decision := service.InspectRequestBlacklist(relayInfo.UsingGroup, meta.CombineText)
		if decision.Hit {
			service.AuditRequestBlacklistHit(c, decision)
			if decision.IsEnforced() {
				newAPIError = types.NewErrorWithStatusCode(
					errors.New(decision.BlockMessage()),
					types.ErrorCodeRequestContentBlocked,
					decision.BlockStatusCode(),
					types.ErrOptionWithSkipRetry(),
				)
				return
			}
		}
	}

	tokens, err := service.EstimateRequestToken(c, meta, relayInfo)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeCountTokenFailed)
		return
	}

	relayInfo.SetEstimatePromptTokens(tokens)

	priceData, err := helper.ModelPriceHelper(c, relayInfo, tokens, meta)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeModelPriceError, types.ErrOptionWithStatusCode(http.StatusBadRequest))
		return
	}

	// common.SetContextKey(c, constant.ContextKeyTokenCountMeta, meta)

	if priceData.FreeModel {
		logger.LogInfo(c, fmt.Sprintf("模型 %s 免费，跳过预扣费", relayInfo.OriginModelName))
	} else {
		newAPIError = service.PreConsumeBilling(c, priceData.QuotaToPreConsume, priceData.QuotaToPreConsumeMin, relayInfo)
		if newAPIError != nil {
			return
		}
	}

	defer func() {
		// Only return quota if downstream failed and quota was actually pre-consumed
		if newAPIError != nil {
			newAPIError = service.NormalizeViolationFeeError(newAPIError)
			if relayInfo.Billing != nil {
				relayInfo.Billing.Refund(c)
			}
			service.ChargeViolationFeeIfNeeded(c, relayInfo, newAPIError)
		}
	}()

	retryParam := &service.RetryParam{
		Ctx:         c,
		TokenGroup:  relayInfo.TokenGroup,
		ModelName:   relayInfo.OriginModelName,
		RequestPath: c.Request.URL.Path,
		Retry:       common.GetPointer(0),
	}
	relayInfo.RetryIndex = 0
	relayInfo.LastError = nil

	// Channel rate-limit token from current iteration. We release it at the top of
	// the next iteration (before acquiring a new one) and via defer on function exit.
	// Token.Release uses sync.Once so double-release is safe.
	var rateLimitToken *channel_limiter.Token
	defer func() {
		if rateLimitToken != nil {
			rateLimitToken.Release()
		}
	}()

	for ; retryParam.GetRetry() <= common.RetryTimes; retryParam.IncreaseRetry() {
		relayInfo.RetryIndex = retryParam.GetRetry()
		// RelayInfo is reused across attempts; discard a failed attempt's
		// zero-charge/output markers before the next upstream response starts.
		relayInfo.ResetAttemptUsageState()
		// LocalCountTokens is still used for the legacy minimum-quota/log-path
		// semantics, so clear the prior attempt's value as well. It must not
		// become a cross-attempt billing veto.
		common.SetContextKey(c, constant.ContextKeyLocalCountTokens, false)
		if rateLimitToken != nil {
			rateLimitToken.Release()
			rateLimitToken = nil
		}
		channel, channelErr := getChannel(c, relayInfo, retryParam)
		if channelErr != nil {
			service.ObserveRoutingEvent(c, service.RoutingEvent{Kind: "selection_failed", Attempt: retryParam.GetRetry() + 1})
			logger.LogError(c, channelErr.Error())
			newAPIError = channelErr
			break
		}

		addUsedChannel(c, channel.Id)
		service.ObserveRoutingEvent(c, service.RoutingEvent{Kind: "attempt", Channel: channel.Id, Attempt: retryParam.GetRetry() + 1})

		// Channel-level rate limit (RPM / concurrency).
		rateLimitCfg := getChannelRateLimitConfig(c, channel)
		if channel_limiter.IsActive(rateLimitCfg) {
			token, decision := channel_limiter.Acquire(c.Request.Context(), channel.Id, rateLimitCfg)
			if decision.Allowed {
				rateLimitToken = token
			} else {
				// Hard affinity (SkipRetryOnFailure=true) demands that requests
				// stay on the original channel even at the cost of failing.
				// Honor that by overriding skip/queue with reject so we 429
				// instead of silently routing to a different channel.
				effectiveOnLimit := rateLimitCfg.OnLimit
				_, specificChannel := c.Get("specific_channel_id")
				if specificChannel || service.ShouldSkipRetryAfterChannelAffinityFailure(c) {
					effectiveOnLimit = channel_limiter.OnLimitReject
				}

				logger.LogWarn(c, fmt.Sprintf("channel %d (%s) rate-limited: reason=%s, action=%s", channel.Id, channel.Name, decision.Reason, effectiveOnLimit))
				service.ObserveRoutingEvent(c, service.RoutingEvent{Kind: "rate_limit", Channel: channel.Id, Reason: effectiveOnLimit, Status: http.StatusTooManyRequests, Attempt: retryParam.GetRetry() + 1})
				rlErr := newChannelRateLimitError(c, false)
				relayInfo.LastError = rlErr
				newAPIError = rlErr
				if effectiveOnLimit == channel_limiter.OnLimitReject {
					newAPIError = newChannelRateLimitError(c, true)
					break
				}
				// skip / queue-timeout / queue-full: signal the affinity layer
				// that this detour is rate-limit driven so it won't displace
				// the original cache-friendly channel via SwitchOnSuccess.
				common.SetContextKey(c, constant.ContextKeyRateLimitSkipped, true)
				relayInfo.InitChannelMeta(c)
				continue
			}
		}

		bodyStorage, bodyErr := common.GetBodyStorage(c)
		if bodyErr != nil {
			// Ensure consistent 413 for oversized bodies even when error occurs later (e.g., retry path)
			if common.IsRequestBodyTooLargeError(bodyErr) || errors.Is(bodyErr, common.ErrRequestBodyTooLarge) {
				newAPIError = types.NewErrorWithStatusCode(bodyErr, types.ErrorCodeReadRequestBodyFailed, http.StatusRequestEntityTooLarge, types.ErrOptionWithSkipRetry())
			} else {
				newAPIError = types.NewErrorWithStatusCode(bodyErr, types.ErrorCodeReadRequestBodyFailed, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
			}
			break
		}
		c.Request.Body = io.NopCloser(bodyStorage)

		// The per-channel gauge is deliberately not gated on the channel rate
		// limiter being configured: an operator most needs to see load on the
		// channels that have no limit yet.
		releaseChannelGauge := realtimemetrics.ChannelAttempt(channel.Id)
		func() {
			// The gauge must be released per attempt even if the handler panics
			// past the recover inside relayAttempt, or the channel looks busy
			// forever on the realtime dashboard.
			defer releaseChannelGauge()
			switch relayFormat {
			case types.RelayFormatOpenAIRealtime:
				newAPIError = relayAttempt(c, relayInfo, relay.WssHelper)
			case types.RelayFormatClaude:
				newAPIError = relayAttempt(c, relayInfo, relay.ClaudeHelper)
			case types.RelayFormatGemini:
				newAPIError = relayAttempt(c, relayInfo, geminiRelayHandler)
			default:
				newAPIError = relayAttempt(c, relayInfo, relayHandler)
			}
		}()
		// An administrator cleared this connection from the console. The channel did
		// nothing wrong, so it stays out of both the error counter and the pressure
		// cooling window; a kill that raced with a completed response changes nothing.
		if relayInfo.SwapAdminKilled() && newAPIError != nil {
			newAPIError = newAdminClearedConnectionError(c)
		} else {
			if shouldRecordChannelError(newAPIError) {
				realtimemetrics.RecordChannelError(channel.Id)
			}
			service.RecordPressureCoolingAttempt(channel.Id, newAPIError)
		}

		if newAPIError == nil {
			relayInfo.LastError = nil
			if relayInfo.HasSendResponse() {
				c.Set("relay_frt_ms", relayInfo.FirstResponseTime.Sub(relayInfo.StartTime).Milliseconds())
			}
			return
		}

		matchStatusCode, matchErrorCode, matchMessage := getErrorFilterMatchInput(newAPIError)
		newAPIError = service.NormalizeViolationFeeError(newAPIError)
		// 错误过滤规则优先取自渠道对象（重试时为完整渠道）；首次尝试的渠道是
		// 从 context 拼出的精简对象（无 Setting），此时回退到 context 中的渠道设置，
		// 与 strip_request_id 一致，确保第一次尝试就能命中改写/替换。
		errorFilterRules := channel.GetSetting().ErrorFilterRules
		if len(errorFilterRules) == 0 {
			if cs, ok := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting); ok {
				errorFilterRules = cs.ErrorFilterRules
			}
		}
		ruleIndex, filterAction := applyChannelErrorFilter(newAPIError, errorFilterRules, matchStatusCode, matchErrorCode, matchMessage)
		service.ObserveRoutingEvent(c, service.RoutingEvent{Kind: "error_filter", Channel: channel.Id, Reason: filterAction, Status: matchStatusCode, RuleIndex: ruleIndex})
		relayInfo.LastError = newAPIError

		processChannelError(c, *types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey, common.GetContextKeyString(c, constant.ContextKeyChannelKey), channel.GetAutoBan()), newAPIError)

		if !shouldRetry(c, newAPIError, common.RetryTimes-retryParam.GetRetry()) {
			break
		}
	}

	if newAPIError != nil && common.GroupMonitoringHook != nil {
		startTime := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
		if startTime.IsZero() {
			startTime = time.Now()
		}
		useTimeMs := int(time.Since(startTime).Milliseconds())
		common.GroupMonitoringHook(
			service.RequestAccountingGroup(c), c.GetInt("channel_id"), relayInfo.UserId, false,
			0, 0, useTimeMs, 0,
			c.GetString("original_model"), newAPIError.StatusCode,
			newAPIError.MaskSensitiveErrorWithStatusCode(), relayInfo.IsStream, c.GetInt(constant.ContextKeyAffinitySelectedChannel) > 0,
		)
	}

	useChannel := c.GetStringSlice("use_channel")
	if len(useChannel) > 1 {
		retryLogStr := fmt.Sprintf("重试：%s", strings.Trim(strings.Join(strings.Fields(fmt.Sprint(useChannel)), "->"), "[]"))
		logger.LogInfo(c, retryLogStr)
	}
	if newAPIError != nil {
		statusCode := newAPIError.StatusCode
		errContent := newAPIError.MaskSensitiveErrorWithStatusCode()
		gopool.Go(func() {
			perfmetrics.RecordRelaySample(relayInfo, false, 0, statusCode, errContent)
		})
	}
}

// recordRelayOutcome reports one finished client request to the realtime
// dashboard. It is registered as a defer rather than called at the tail of
// Relay: the success path returns from inside the retry loop, so a
// tail-position hook would only ever see failures.
func recordRelayOutcome(relayInfo *relaycommon.RelayInfo, apiErr *types.NewAPIError) {
	if apiErr != nil && apiErr.GetErrorCode() == types.ErrorCodeRequestContentBlocked {
		return
	}
	// A client that hung up mid-stream is reported separately; it is charged to
	// errors only when the relay itself also failed.
	clientGone := relayInfo != nil && relayInfo.StreamStatus != nil &&
		relayInfo.StreamStatus.EndReason == relaycommon.StreamEndReasonClientGone
	realtimemetrics.RecordRelayOutcome(apiErr == nil, clientGone)
}

var upgrader = websocket.Upgrader{
	Subprotocols: []string{"realtime"}, // WS 握手支持的协议，如果有使用 Sec-WebSocket-Protocol，则必须在此声明对应的 Protocol TODO add other protocol
	CheckOrigin: func(r *http.Request) bool {
		return true // 允许跨域
	},
}

func addUsedChannel(c *gin.Context, channelId int) {
	useChannel := c.GetStringSlice("use_channel")
	useChannel = append(useChannel, fmt.Sprintf("%d", channelId))
	c.Set("use_channel", useChannel)
}

func fastTokenCountMetaForPricing(request dto.Request) *types.TokenCountMeta {
	if request == nil {
		return &types.TokenCountMeta{}
	}
	meta := &types.TokenCountMeta{
		TokenType: types.TokenTypeTokenizer,
	}
	switch r := request.(type) {
	case *dto.GeneralOpenAIRequest:
		maxCompletionTokens := lo.FromPtrOr(r.MaxCompletionTokens, uint(0))
		maxTokens := lo.FromPtrOr(r.MaxTokens, uint(0))
		if maxCompletionTokens > maxTokens {
			meta.MaxTokens = int(maxCompletionTokens)
		} else {
			meta.MaxTokens = int(maxTokens)
		}
	case *dto.OpenAIResponsesRequest:
		meta.MaxTokens = int(lo.FromPtrOr(r.MaxOutputTokens, uint(0)))
	case *dto.ClaudeRequest:
		meta.MaxTokens = int(lo.FromPtr(r.MaxTokens))
	case *dto.ImageRequest:
		// Pricing for image requests depends on ImagePriceRatio; safe to compute even when CountToken is disabled.
		return r.GetTokenCountMeta()
	default:
		// Best-effort: leave CombineText empty to avoid large allocations.
	}
	return meta
}

func getChannel(c *gin.Context, info *relaycommon.RelayInfo, retryParam *service.RetryParam) (*model.Channel, *types.NewAPIError) {
	if info.ChannelMeta == nil {
		autoBanInt := 1
		if !c.GetBool("auto_ban") {
			autoBanInt = 0
		}
		selectedChannel := &model.Channel{
			Id:      c.GetInt("channel_id"),
			Type:    c.GetInt("channel_type"),
			Name:    c.GetString("channel_name"),
			AutoBan: &autoBanInt,
			ChannelInfo: model.ChannelInfo{
				IsMultiKey: common.GetContextKeyBool(c, constant.ContextKeyChannelIsMultiKey),
			},
		}
		if channelSetting, ok := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting); ok {
			selectedChannel.SetSetting(channelSetting)
		}
		return selectedChannel, nil
	}
	channel, selectGroup, err := service.CacheGetRandomSatisfiedChannel(retryParam)

	info.PriceData.GroupRatioInfo = helper.HandleGroupRatio(c, info)

	if err != nil {
		logger.LogError(c, fmt.Sprintf("get channel failed (retry): group=%s model=%s err=%s", selectGroup, info.OriginModelName, err.Error()))
		return nil, types.NewError(errors.New(i18n.T(c, i18n.MsgChannelNoAvailable)), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}
	if channel == nil {
		logger.LogError(c, fmt.Sprintf("no available channel (retry): group=%s model=%s", selectGroup, info.OriginModelName))
		return nil, types.NewError(errors.New(i18n.T(c, i18n.MsgChannelNoAvailable)), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}

	newAPIError := middleware.SetupContextForSelectedChannel(c, channel, info.OriginModelName)
	if newAPIError != nil {
		return nil, newAPIError
	}
	return channel, nil
}

func getChannelRateLimitConfig(c *gin.Context, channel *model.Channel) *dto.ChannelRateLimit {
	rateLimitCfg := channel.GetSetting().RateLimit
	if rateLimitCfg == nil {
		if ctxSetting, ok := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting); ok {
			rateLimitCfg = ctxSetting.RateLimit
		}
	}
	return rateLimitCfg
}

func newChannelRateLimitError(c *gin.Context, skipRetry bool) *types.NewAPIError {
	message := errors.New(i18n.T(c, i18n.MsgChannelRateLimited))
	if skipRetry {
		return types.NewErrorWithStatusCode(message, types.ErrorCodeChannelRateLimited, http.StatusTooManyRequests, types.ErrOptionWithSkipRetry())
	}
	return types.NewErrorWithStatusCode(message, types.ErrorCodeChannelRateLimited, http.StatusTooManyRequests)
}

// newAdminClearedConnectionError replaces the upstream error of an attempt an
// administrator tore down from the console. It is SkipRetry because the next
// attempt would only re-enter the same queue, and 503 so downstream retry logic
// still applies. The message names neither channel nor group.
func newAdminClearedConnectionError(c *gin.Context) *types.NewAPIError {
	message := errors.New(i18n.T(c, i18n.MsgChannelConnectionCleared))
	return types.NewErrorWithStatusCode(message, types.ErrorCodeConnectionCleared, http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
}

func getErrorFilterMatchInput(apiErr *types.NewAPIError) (statusCode int, errorCode string, message string) {
	if apiErr == nil {
		return 0, "", ""
	}
	oaiErr := apiErr.ToOpenAIError()
	msg := common.StripProxyIdSuffixes(oaiErr.Message)
	if oaiErr.Code == nil {
		return apiErr.StatusCode, "", msg
	}
	return apiErr.StatusCode, fmt.Sprintf("%v", oaiErr.Code), msg
}

func applyChannelErrorFilter(apiErr *types.NewAPIError, rules []dto.ErrorFilterRule, statusCode int, errorCode string, message string) (int, string) {
	if apiErr == nil || len(rules) == 0 {
		return 0, "no_match"
	}

	matched, rule := service.MatchErrorFilter(rules, statusCode, errorCode, message)
	if !matched || rule == nil {
		return 0, "no_match"
	}
	ruleIndex := 0
	for i := range rules {
		if rule == &rules[i] {
			ruleIndex = i + 1
			break
		}
	}

	action := strings.ToLower(strings.TrimSpace(rule.Action))
	switch action {
	case "rewrite":
		if rule.RewriteMessage != "" {
			apiErr.SetMessage(rule.RewriteMessage)
		}
		apiErr.SetSkipRetry(true)
	case "replace":
		if rule.ReplaceStatusCode > 0 {
			apiErr.SetStatusCode(rule.ReplaceStatusCode)
		}
		if rule.ReplaceMessage != "" {
			apiErr.SetMessage(rule.ReplaceMessage)
		}
		apiErr.SetSkipRetry(true)
	case "retry":
		apiErr.SetForceRetry(true)
	default:
		action = "unsupported_action"
	}
	return ruleIndex, action
}

func shouldRetry(c *gin.Context, openaiErr *types.NewAPIError, retryTimes int) (retry bool) {
	reason := "status_policy"
	defer func() {
		status := 0
		if openaiErr != nil {
			status = openaiErr.StatusCode
		}
		kind := "retry_denied"
		if retry {
			kind = "retry_allowed"
		}
		channelID := 0
		if c != nil {
			channelID = c.GetInt("channel_id")
		}
		service.ObserveRoutingEvent(c, service.RoutingEvent{Kind: kind, Channel: channelID, Status: status, Reason: reason})
	}()
	if openaiErr == nil {
		reason = "no_error"
		return false
	}
	if openaiErr.IsForceRetry() {
		reason = "forced_by_error_filter"
		return true
	}
	if service.ShouldSkipRetryAfterChannelAffinityFailure(c) {
		reason = "hard_affinity"
		return false
	}
	if types.IsChannelError(openaiErr) {
		reason = "channel_error"
		return true
	}
	if types.IsSkipRetryError(openaiErr) {
		reason = "skip_retry_error"
		return false
	}
	if retryTimes <= 0 {
		reason = "retry_budget_exhausted"
		return false
	}
	if _, ok := c.Get("specific_channel_id"); ok {
		reason = "explicit_channel"
		return false
	}
	code := openaiErr.StatusCode
	if code >= 200 && code < 300 {
		reason = "successful_status"
		return false
	}
	if code < 100 || code > 599 {
		reason = "invalid_status"
		return true
	}
	if operation_setting.IsAlwaysSkipRetryCode(openaiErr.GetErrorCode()) {
		reason = "non_retryable_error_code"
		return false
	}
	return operation_setting.ShouldRetryByStatusCode(code)
}

func processChannelError(c *gin.Context, channelError types.ChannelError, err *types.NewAPIError) {
	logger.LogError(c, fmt.Sprintf("channel error (channel #%d, status code: %d): %s", channelError.ChannelId, err.StatusCode, common.LocalLogPreview(err.Error())))
	// 不要使用context获取渠道信息，异步处理时可能会出现渠道信息不一致的情况
	// do not use context to get channel info, there may be inconsistent channel info when processing asynchronously
	if !err.IsSkipRetry() && service.ShouldDisableChannel(err) && channelError.AutoBan {
		gopool.Go(func() {
			service.DisableChannel(channelError, err.ErrorWithStatusCode())
		})
	}

	if constant.ErrorLogEnabled && types.IsRecordErrorLog(err) {
		userId := c.GetInt("id")
		tokenName := c.GetString("token_name")
		modelName := c.GetString("original_model")
		tokenId := c.GetInt("token_id")
		userGroup := service.RequestAccountingGroup(c)
		channelId := c.GetInt("channel_id")
		other := make(map[string]interface{})
		if c.Request != nil && c.Request.URL != nil {
			other["request_path"] = c.Request.URL.Path
		}
		other["error_type"] = err.GetErrorType()
		other["error_code"] = err.GetErrorCode()
		if internalErrorCode := common.ClassifyInternalErrorCode(err.Error()); internalErrorCode != "" {
			other["internal_error_code"] = internalErrorCode
		}
		other["status_code"] = err.StatusCode
		other["channel_id"] = channelId
		adminInfo := make(map[string]interface{})
		adminInfo["channel_name"] = c.GetString("channel_name")
		adminInfo["channel_type"] = c.GetInt("channel_type")
		adminInfo["use_channel"] = c.GetStringSlice("use_channel")
		isMultiKey := common.GetContextKeyBool(c, constant.ContextKeyChannelIsMultiKey)
		if isMultiKey {
			adminInfo["is_multi_key"] = true
			adminInfo["multi_key_index"] = common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex)
		}
		service.AppendChannelAffinityAdminInfo(c, adminInfo)
		other["admin_info"] = adminInfo
		if rawAudit, ok := c.Get("risk_audit"); ok {
			if audit, ok := rawAudit.(*types.RiskAudit); ok {
				service.AppendRiskAuditToOther(other, audit)
			}
		}
		startTime := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
		if startTime.IsZero() {
			startTime = time.Now()
		}
		useTimeSeconds := int(time.Since(startTime).Seconds())
		errorContent := err.MaskSensitiveErrorWithStatusCode()
		if channelSetting, ok := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting); ok && channelSetting.StripRequestId {
			errorContent = common.StripLocalRequestId(errorContent)
		}
		model.RecordErrorLog(c, userId, channelId, modelName, tokenName, errorContent, tokenId, useTimeSeconds, common.GetContextKeyBool(c, constant.ContextKeyIsStream), userGroup, other)
	}

}

func RelayMidjourney(c *gin.Context) {
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatMjProxy, nil, nil)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"description": fmt.Sprintf("failed to generate relay info: %s", err.Error()),
			"type":        "upstream_error",
			"code":        4,
		})
		return
	}

	var mjErr *dto.MidjourneyResponse
	switch relayInfo.RelayMode {
	case relayconstant.RelayModeMidjourneyNotify:
		mjErr = relay.RelayMidjourneyNotify(c)
	case relayconstant.RelayModeMidjourneyTaskFetch, relayconstant.RelayModeMidjourneyTaskFetchByCondition:
		mjErr = relay.RelayMidjourneyTask(c, relayInfo.RelayMode)
	case relayconstant.RelayModeMidjourneyTaskImageSeed:
		mjErr = relay.RelayMidjourneyTaskImageSeed(c)
	case relayconstant.RelayModeSwapFace:
		mjErr = relay.RelaySwapFace(c, relayInfo)
	default:
		mjErr = relay.RelayMidjourneySubmit(c, relayInfo)
	}
	//err = relayMidjourneySubmit(c, relayMode)
	log.Println(mjErr)
	if mjErr != nil {
		statusCode := http.StatusBadRequest
		if mjErr.Code == 30 {
			mjErr.Result = "当前分组负载已饱和，请稍后再试，或升级账户以提升服务质量。"
			statusCode = http.StatusTooManyRequests
		}
		description, _ := common.RedactPublicErrorMessage(fmt.Sprintf("%s %s", mjErr.Description, mjErr.Result), statusCode, c.GetString(common.RequestIdKey))
		c.JSON(statusCode, gin.H{
			"description": description,
			"type":        "upstream_error",
			"code":        mjErr.Code,
		})
		channelId := c.GetInt("channel_id")
		logger.LogError(c, fmt.Sprintf("relay error (channel #%d, status code %d): %s", channelId, statusCode, fmt.Sprintf("%s %s", mjErr.Description, mjErr.Result)))
	}
}

func RelayNotImplemented(c *gin.Context) {
	err := types.OpenAIError{
		Message: "API not implemented",
		Type:    "new_api_error",
		Param:   "",
		Code:    "api_not_implemented",
	}
	c.JSON(http.StatusNotImplemented, gin.H{
		"error": err,
	})
}

func RelayNotFound(c *gin.Context) {
	err := types.OpenAIError{
		Message: fmt.Sprintf("Invalid URL (%s %s)", c.Request.Method, c.Request.URL.Path),
		Type:    "invalid_request_error",
		Param:   "",
		Code:    "",
	}
	c.JSON(http.StatusNotFound, gin.H{
		"error": err,
	})
}

func RelayTaskFetch(c *gin.Context) {
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, &dto.TaskError{
			Code:       "gen_relay_info_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}
	if taskErr := relay.RelayTaskFetch(c, relayInfo.RelayMode); taskErr != nil {
		respondTaskError(c, taskErr)
	}
}

func RelayTask(c *gin.Context) {
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, &dto.TaskError{
			Code:       "gen_relay_info_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}

	if taskErr := relay.ResolveOriginTask(c, relayInfo); taskErr != nil {
		respondTaskError(c, taskErr)
		return
	}
	// Jimeng uses this POST handler for both submit and GetResult; relay mode is
	// the authoritative fetch discriminator after its request converter runs.
	if relayInfo.RelayMode != relayconstant.RelayModeVideoFetchByID {
		if !middleware.EnforceModelNameRPMForTask(c, relayInfo.OriginModelName, relayInfo.UsingGroup, c.Request.URL.Path) {
			return
		}
	}

	var result *relay.TaskSubmitResult
	var taskErr *dto.TaskError
	defer func() {
		if taskErr != nil && relayInfo.Billing != nil {
			relayInfo.Billing.Refund(c)
		}
	}()

	retryParam := &service.RetryParam{
		Ctx:         c,
		TokenGroup:  relayInfo.TokenGroup,
		ModelName:   relayInfo.OriginModelName,
		RequestPath: c.Request.URL.Path,
		Retry:       common.GetPointer(0),
	}

	result, taskErr = relayTaskSubmitWithRetry(c, relayInfo, retryParam, common.RetryTimes, taskRelaySubmitDependencies{
		getChannel: getChannel,
		acquireRateLimit: func(ctx context.Context, channelID int, cfg *dto.ChannelRateLimit) (rateLimitReleaser, channel_limiter.Decision) {
			token, decision := channel_limiter.Acquire(ctx, channelID, cfg)
			return token, decision
		},
		submit: relay.RelayTaskSubmit,
	})

	if taskErr != nil && !taskErr.LocalError && common.GroupMonitoringHook != nil {
		startTime := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
		if startTime.IsZero() {
			startTime = time.Now()
		}
		useTimeMs := int(time.Since(startTime).Milliseconds())
		common.GroupMonitoringHook(
			service.RequestAccountingGroup(c), c.GetInt("channel_id"), relayInfo.UserId, false,
			0, 0, useTimeMs, 0,
			c.GetString("original_model"), taskErr.StatusCode, "", relayInfo.IsStream, c.GetInt(constant.ContextKeyAffinitySelectedChannel) > 0,
		)
	}

	useChannel := c.GetStringSlice("use_channel")
	if len(useChannel) > 1 {
		retryLogStr := fmt.Sprintf("重试：%s", strings.Trim(strings.Join(strings.Fields(fmt.Sprint(useChannel)), "->"), "[]"))
		logger.LogInfo(c, retryLogStr)
	}

	// ── 成功：结算 + 日志 + 插入任务 ──
	if taskErr == nil {
		if settleErr := service.SettleBilling(c, relayInfo, result.Quota); settleErr != nil {
			common.SysError("settle task billing error: " + settleErr.Error())
		}
		service.LogTaskConsumption(c, relayInfo)

		task := model.InitTask(result.Platform, relayInfo)
		if liability := relayInfo.RefundLiability; liability != nil {
			model.HoldRefundLiability(liability)
			if !liability.Failed.Load() {
				task.PrivateData.RefundLiabilityID = liability.ID
			}
		}
		task.PrivateData.UserRouting, _ = common.GetContextKeyType[*dto.UserRoutingInfo](c, constant.ContextKeyUserRouting)
		task.PrivateData.UpstreamTaskID = result.UpstreamTaskID
		task.PrivateData.BillingSource = relayInfo.BillingSource
		task.PrivateData.SubscriptionId = relayInfo.SubscriptionId
		task.PrivateData.TokenId = relayInfo.TokenId
		task.PrivateData.TokenPeriodStartAt = relayInfo.TokenPeriodStartAt
		task.PrivateData.NodeName = common.NodeName
		task.PrivateData.BillingContext = &model.TaskBillingContext{
			ModelPrice:      relayInfo.PriceData.ModelPrice,
			GroupRatio:      relayInfo.PriceData.GroupRatioInfo.GroupRatio,
			ModelRatio:      relayInfo.PriceData.ModelRatio,
			OtherRatios:     relayInfo.PriceData.OtherRatios(),
			OriginModelName: relayInfo.OriginModelName,
			PerCallBilling:  common.StringsContains(constant.TaskPricePatches, relayInfo.OriginModelName) || relayInfo.PriceData.UsePrice,
		}
		task.Quota = result.Quota
		task.Data = result.TaskData
		task.Action = relayInfo.Action
		if insertErr := task.Insert(); insertErr != nil {
			common.SysError("insert task error: " + insertErr.Error())
		}
	}

	if taskErr != nil {
		respondTaskError(c, taskErr)
	}
}

type rateLimitReleaser interface {
	Release()
}

type taskRelaySubmitDependencies struct {
	getChannel       func(*gin.Context, *relaycommon.RelayInfo, *service.RetryParam) (*model.Channel, *types.NewAPIError)
	acquireRateLimit func(context.Context, int, *dto.ChannelRateLimit) (rateLimitReleaser, channel_limiter.Decision)
	submit           func(*gin.Context, *relaycommon.RelayInfo) (*relay.TaskSubmitResult, *dto.TaskError)
}

func relayTaskSubmitWithRetry(
	c *gin.Context,
	relayInfo *relaycommon.RelayInfo,
	retryParam *service.RetryParam,
	maxRetries int,
	dependencies taskRelaySubmitDependencies,
) (*relay.TaskSubmitResult, *dto.TaskError) {
	var result *relay.TaskSubmitResult
	var taskErr *dto.TaskError
	var rateLimitToken rateLimitReleaser
	defer func() {
		if rateLimitToken != nil {
			rateLimitToken.Release()
		}
	}()

	for ; retryParam.GetRetry() <= maxRetries; retryParam.IncreaseRetry() {
		if rateLimitToken != nil {
			rateLimitToken.Release()
			rateLimitToken = nil
		}

		var channel *model.Channel
		lockedChannel := false
		if lockedCh, ok := relayInfo.LockedChannel.(*model.Channel); ok && lockedCh != nil {
			channel = lockedCh
			lockedChannel = true
			if retryParam.GetRetry() > 0 {
				if setupErr := middleware.SetupContextForSelectedChannel(c, channel, relayInfo.OriginModelName); setupErr != nil {
					taskErr = service.TaskErrorWrapperLocal(setupErr.Err, "setup_locked_channel_failed", http.StatusInternalServerError)
					break
				}
			}
		} else {
			var channelErr *types.NewAPIError
			channel, channelErr = dependencies.getChannel(c, relayInfo, retryParam)
			if channelErr != nil {
				logger.LogError(c, channelErr.Error())
				taskErr = service.TaskErrorWrapperLocal(channelErr.Err, "get_channel_failed", http.StatusInternalServerError)
				break
			}
		}

		addUsedChannel(c, channel.Id)

		rateLimitCfg := getChannelRateLimitConfig(c, channel)
		if channel_limiter.IsActive(rateLimitCfg) {
			token, decision := dependencies.acquireRateLimit(c.Request.Context(), channel.Id, rateLimitCfg)
			if decision.Allowed {
				rateLimitToken = token
			} else {
				effectiveOnLimit := rateLimitCfg.OnLimit
				_, specificChannel := c.Get("specific_channel_id")
				if lockedChannel || specificChannel || service.ShouldSkipRetryAfterChannelAffinityFailure(c) {
					effectiveOnLimit = channel_limiter.OnLimitReject
				}

				logger.LogWarn(c, fmt.Sprintf("channel %d (%s) rate-limited: reason=%s, action=%s", channel.Id, channel.Name, decision.Reason, effectiveOnLimit))
				rlErr := newChannelRateLimitError(c, false)
				relayInfo.LastError = rlErr
				taskErr = service.TaskErrorWrapperLocal(rlErr.Err, string(types.ErrorCodeChannelRateLimited), http.StatusTooManyRequests)
				if effectiveOnLimit == channel_limiter.OnLimitReject {
					break
				}

				common.SetContextKey(c, constant.ContextKeyRateLimitSkipped, true)
				relayInfo.InitChannelMeta(c)
				continue
			}
		}

		bodyStorage, bodyErr := common.GetBodyStorage(c)
		if bodyErr != nil {
			if common.IsRequestBodyTooLargeError(bodyErr) || errors.Is(bodyErr, common.ErrRequestBodyTooLarge) {
				taskErr = service.TaskErrorWrapperLocal(bodyErr, "read_request_body_failed", http.StatusRequestEntityTooLarge)
			} else {
				taskErr = service.TaskErrorWrapperLocal(bodyErr, "read_request_body_failed", http.StatusBadRequest)
			}
			break
		}
		c.Request.Body = io.NopCloser(bodyStorage)

		releaseChannelGauge := realtimemetrics.ChannelAttempt(channel.Id)
		func() {
			// submit has no panic recovery of its own, so the release must be a
			// defer: a panicking adaptor would otherwise leave the gauge raised.
			defer releaseChannelGauge()
			result, taskErr = dependencies.submit(c, relayInfo)
		}()
		// Same contract as the relay loop: an administrator-cleared attempt is not a
		// channel fault, and retrying would only re-enter the same queue.
		adminKilled := relayInfo.SwapAdminKilled() && taskErr != nil
		if adminKilled {
			taskErr = service.TaskErrorWrapperLocal(errors.New(i18n.T(c, i18n.MsgChannelConnectionCleared)),
				string(types.ErrorCodeConnectionCleared), http.StatusServiceUnavailable)
		} else if shouldRecordTaskChannelError(taskErr) {
			realtimemetrics.RecordChannelError(channel.Id)
		}
		if rateLimitToken != nil {
			rateLimitToken.Release()
			rateLimitToken = nil
		}
		if taskErr == nil || adminKilled {
			break
		}

		if !taskErr.LocalError {
			processChannelError(c,
				*types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey,
					common.GetContextKeyString(c, constant.ContextKeyChannelKey), channel.GetAutoBan()),
				types.NewOpenAIError(taskErr.Error, types.ErrorCodeBadResponseStatusCode, taskErr.StatusCode))
		}

		if !shouldRetryTaskRelay(c, channel.Id, taskErr, maxRetries-retryParam.GetRetry()) {
			break
		}
	}

	return result, taskErr
}

// respondTaskError 统一输出 Task 错误响应（含 429 限流提示改写）
func respondTaskError(c *gin.Context, taskErr *dto.TaskError) {
	public := *taskErr
	taskErr = &public
	redacted := false
	probe, err := common.Marshal(map[string]interface{}{"error": taskErr})
	if err == nil {
		if clean, changed := common.ProjectPublicErrorJSON(probe, taskErr.StatusCode, c.GetString(common.RequestIdKey), service.RequestUserRoute(c) != nil); changed {
			var envelope struct {
				Error dto.TaskError `json:"error"`
			}
			if common.Unmarshal(clean, &envelope) == nil {
				taskErr.Message = envelope.Error.Message
				taskErr.Code = envelope.Error.Code
				taskErr.Data = nil
				redacted = true
			}
		}
	}
	if !redacted {
		if taskErr.Code == string(types.ErrorCodeChannelRateLimited) {
			taskErr.Message = i18n.T(c, i18n.MsgChannelRateLimited)
		} else if taskErr.StatusCode == http.StatusTooManyRequests {
			taskErr.Message = "当前分组上游负载已饱和，请稍后再试"
		}
	}
	c.JSON(taskErr.StatusCode, taskErr)
}

func shouldRetryTaskRelay(c *gin.Context, channelId int, taskErr *dto.TaskError, retryTimes int) bool {
	if taskErr == nil {
		return false
	}
	if service.ShouldSkipRetryAfterChannelAffinityFailure(c) {
		return false
	}
	if retryTimes <= 0 {
		return false
	}
	if _, ok := c.Get("specific_channel_id"); ok {
		return false
	}
	if taskErr.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if taskErr.StatusCode == 307 {
		return true
	}
	if taskErr.StatusCode/100 == 5 {
		// 超时不重试
		if operation_setting.IsAlwaysSkipRetryStatusCode(taskErr.StatusCode) {
			return false
		}
		return true
	}
	if taskErr.StatusCode == http.StatusBadRequest {
		return false
	}
	if taskErr.StatusCode == 408 {
		// azure处理超时不重试
		return false
	}
	if taskErr.LocalError {
		return false
	}
	if taskErr.StatusCode/100 == 2 {
		return false
	}
	return true
}
