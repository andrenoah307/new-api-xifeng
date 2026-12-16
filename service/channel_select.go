package service

import (
	"context"
	"errors"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/channel_limiter"
	"github.com/QuantumNous/new-api/setting"
	"github.com/gin-gonic/gin"
)

type channelLimitBatchChecker func(context.Context, map[int]*dto.ChannelRateLimit) map[int]channel_limiter.Decision

type RetryParam struct {
	Ctx         *gin.Context
	TokenGroup  string
	ModelName   string
	RequestPath string
	// UserGroup is the caller's user group, used to honour a channel's excluded
	// user groups. It is resolved from the request context by
	// CacheGetRandomSatisfiedChannel, so callers do not have to set it; tests may
	// set it directly to drive selection without a gin context.
	UserGroup    string
	Retry        *int
	resetNextTry bool
	checkBatch   channelLimitBatchChecker
}

func (p *RetryParam) GetRetry() int {
	if p.Retry == nil {
		return 0
	}
	return *p.Retry
}

func (p *RetryParam) SetRetry(retry int) {
	p.Retry = &retry
}

func (p *RetryParam) IncreaseRetry() {
	if p.resetNextTry {
		p.resetNextTry = false
		return
	}
	if p.Retry == nil {
		p.Retry = new(int)
	}
	*p.Retry++
}

func (p *RetryParam) ResetRetryNextTry() {
	p.resetNextTry = true
}

// ShouldPreFilterChannelRateLimit reports whether capacity peeking may divert a
// request from this channel. Only the default/explicit skip policy is safe to
// pre-filter; queue and reject must reach the authoritative Acquire call.
func ShouldPreFilterChannelRateLimit(cfg *dto.ChannelRateLimit) bool {
	if !channel_limiter.IsActive(cfg) {
		return false
	}
	return cfg.OnLimit == "" || cfg.OnLimit == channel_limiter.OnLimitSkip
}

func selectRandomSatisfiedChannel(param *RetryParam, group string, retry int) (*model.Channel, error) {
	targetGroup := UserRoutingTargetGroup(param.Ctx, group, param.ModelName)
	candidates, err := model.GetSatisfiedChannelCandidates(targetGroup, param.ModelName, retry, param.RequestPath, param.UserGroup)
	if err != nil || len(candidates) == 0 {
		return nil, err
	}

	configs := make(map[int]*dto.ChannelRateLimit, len(candidates))
	for _, candidate := range candidates {
		cfg := candidate.GetSetting().RateLimit
		if ShouldPreFilterChannelRateLimit(cfg) {
			configs[candidate.Id] = cfg
		}
	}
	if len(configs) > 0 {
		requestCtx := context.Background()
		if param.Ctx != nil && param.Ctx.Request != nil {
			requestCtx = param.Ctx.Request.Context()
		}
		checkBatch := param.checkBatch
		if checkBatch == nil {
			checkBatch = channel_limiter.CheckOnlyBatch
		}
		decisions := checkBatch(requestCtx, configs)
		available := make([]*model.Channel, 0, len(candidates))
		for _, candidate := range candidates {
			if _, shouldCheck := configs[candidate.Id]; shouldCheck {
				decision, checked := decisions[candidate.Id]
				if checked && !decision.Allowed {
					continue
				}
			}
			available = append(available, candidate)
		}
		if len(available) > 0 {
			candidates = available
		}
	}

	channel, err := model.SelectRandomSatisfiedChannel(candidates)
	if err == nil && channel != nil {
		SetUserRoutingSelection(param.Ctx, group, param.ModelName)
	}
	return channel, err
}

// CacheGetRandomSatisfiedChannel tries to get a random channel that satisfies the requirements.
// 尝试获取一个满足要求的随机渠道。
//
// For "auto" tokenGroup with cross-group Retry enabled:
// 对于启用了跨分组重试的 "auto" tokenGroup：
//
//   - Each group will exhaust all its priorities before moving to the next group.
//     每个分组会用完所有优先级后才会切换到下一个分组。
//
//   - Uses ContextKeyAutoGroupIndex to track current group index.
//     使用 ContextKeyAutoGroupIndex 跟踪当前分组索引。
//
//   - Uses ContextKeyAutoGroupRetryIndex to track the global Retry count when current group started.
//     使用 ContextKeyAutoGroupRetryIndex 跟踪当前分组开始时的全局重试次数。
//
//   - priorityRetry = Retry - startRetryIndex, represents the priority level within current group.
//     priorityRetry = Retry - startRetryIndex，表示当前分组内的优先级级别。
//
//   - When GetRandomSatisfiedChannel returns nil (priorities exhausted), moves to next group.
//     当 GetRandomSatisfiedChannel 返回 nil（优先级用完）时，切换到下一个分组。
//
// Example flow (2 groups, each with 2 priorities, RetryTimes=3):
// 示例流程（2个分组，每个有2个优先级，RetryTimes=3）：
//
//	Retry=0: GroupA, priority0 (startRetryIndex=0, priorityRetry=0)
//	         分组A, 优先级0
//
//	Retry=1: GroupA, priority1 (startRetryIndex=0, priorityRetry=1)
//	         分组A, 优先级1
//
//	Retry=2: GroupA exhausted → GroupB, priority0 (startRetryIndex=2, priorityRetry=0)
//	         分组A用完 → 分组B, 优先级0
//
//	Retry=3: GroupB, priority1 (startRetryIndex=2, priorityRetry=1)
//	         分组B, 优先级1
func CacheGetRandomSatisfiedChannel(param *RetryParam) (*model.Channel, string, error) {
	var channel *model.Channel
	var err error
	selectGroup := param.TokenGroup
	userGroup := common.GetContextKeyString(param.Ctx, constant.ContextKeyUserGroup)
	// Resolve once here rather than at every construction site: a call site that
	// forgot to populate it would silently re-open an excluded, loss-making route.
	if param.UserGroup == "" {
		param.UserGroup = userGroup
	}

	if param.TokenGroup == "auto" {
		if len(setting.GetAutoGroups()) == 0 {
			return nil, selectGroup, errors.New("auto groups is not enabled")
		}
		autoGroups := GetUserAutoGroup(userGroup)

		// startGroupIndex: the group index to start searching from
		// startGroupIndex: 开始搜索的分组索引
		startGroupIndex := 0
		crossGroupRetry := common.GetContextKeyBool(param.Ctx, constant.ContextKeyTokenCrossGroupRetry)

		if lastGroupIndex, exists := common.GetContextKey(param.Ctx, constant.ContextKeyAutoGroupIndex); exists {
			if idx, ok := lastGroupIndex.(int); ok {
				startGroupIndex = idx
			}
		}

		for i := startGroupIndex; i < len(autoGroups); i++ {
			autoGroup := autoGroups[i]
			// Calculate priorityRetry for current group
			// 计算当前分组的 priorityRetry
			priorityRetry := param.GetRetry()
			// If moved to a new group, reset priorityRetry and update startRetryIndex
			// 如果切换到新分组，重置 priorityRetry 并更新 startRetryIndex
			if i > startGroupIndex {
				priorityRetry = 0
			}
			logger.LogDebug(param.Ctx, "Auto selecting group: %s, priorityRetry: %d", autoGroup, priorityRetry)

			// Resolve eligibility before routing. A pool must not create a new auto
			// price tier or silently move the request to a different price tier.
			routed := UserRoutingTargetGroup(param.Ctx, autoGroup, param.ModelName) != autoGroup
			if routed {
				source, lookupErr := model.GetSatisfiedChannelCandidates(autoGroup, param.ModelName, priorityRetry, param.RequestPath, param.UserGroup)
				if lookupErr != nil {
					return nil, autoGroup, lookupErr
				}
				if len(source) == 0 {
					continue
				}
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroup, autoGroup)
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroupIndex, i)
			}
			channel, err = selectRandomSatisfiedChannel(param, autoGroup, priorityRetry)
			if err != nil || (routed && channel == nil) {
				return nil, autoGroup, err
			}
			if channel == nil {
				// Current group has no available channel for this model, try next group
				// 当前分组没有该模型的可用渠道，尝试下一个分组
				logger.LogDebug(param.Ctx, "No available channel in group %s for model %s at priorityRetry %d, trying next group", autoGroup, param.ModelName, priorityRetry)
				// 重置状态以尝试下一个分组
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroupIndex, i+1)
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroupRetryIndex, 0)
				// Reset retry counter so outer loop can continue for next group
				// 重置重试计数器，以便外层循环可以为下一个分组继续
				param.SetRetry(0)
				continue
			}
			common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroup, autoGroup)
			selectGroup = autoGroup
			logger.LogDebug(param.Ctx, "Auto selected group: %s", autoGroup)

			// Prepare state for next retry
			// 为下一次重试准备状态
			if crossGroupRetry && priorityRetry >= common.RetryTimes {
				// Current group has exhausted all retries, prepare to switch to next group
				// This request still uses current group, but next retry will use next group
				// 当前分组已用完所有重试次数，准备切换到下一个分组
				// 本次请求仍使用当前分组，但下次重试将使用下一个分组
				logger.LogDebug(param.Ctx, "Current group %s retries exhausted (priorityRetry=%d >= RetryTimes=%d), preparing switch to next group for next retry", autoGroup, priorityRetry, common.RetryTimes)
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroupIndex, i+1)
				// Reset retry counter so outer loop can continue for next group
				// 重置重试计数器，以便外层循环可以为下一个分组继续
				param.SetRetry(0)
				param.ResetRetryNextTry()
			} else {
				// Stay in current group, save current state
				// 保持在当前分组，保存当前状态
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroupIndex, i)
			}
			break
		}
	} else {
		channel, err = selectRandomSatisfiedChannel(param, param.TokenGroup, param.GetRetry())
		if err != nil {
			return nil, param.TokenGroup, err
		}
	}
	return channel, selectGroup, nil
}
