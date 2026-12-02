package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/samber/hot"
	"golang.org/x/sync/singleflight"
)

var geminiDiscoveryCache = hot.NewHotCache[string, map[string]dto.GeminiModel](hot.LRU, 32).WithTTL(5 * time.Minute).Build()
var geminiDiscoveryFetch singleflight.Group

// GeminiModelFallback only advertises capabilities for reviewed, exact model IDs.
func GeminiModelFallback(name string) dto.GeminiModel {
	name = strings.TrimPrefix(name, "models/")
	out := dto.GeminiModel{Name: "models/" + name, BaseModelId: name, DisplayName: name}
	switch name {
	case "gemini-4-neon", "gemini-4-hydrogen":
		out.SupportedThinkingLevels = []string{"low", "medium", "high", "xhigh"}
	case "gemini-4-carbon", "gemini-4-argon":
		out.SupportedThinkingLevels = []string{"low", "medium", "high"}
	default:
		return out
	}
	out.Thinking = common.GetPointer(true)
	out.InputTokenLimit = common.GetPointer(1048576)
	out.OutputTokenLimit = common.GetPointer(65536)
	out.SupportedGenerationMethods = []string{"generateContent", "countTokens"}
	return out
}

// MergeGeminiModelMetadata preserves explicit false/zero values from upstream.
func MergeGeminiModelMetadata(upstream, fallback dto.GeminiModel) dto.GeminiModel {
	if upstream.DisplayName == "" {
		upstream.DisplayName = fallback.DisplayName
	}
	if upstream.Version == "" {
		upstream.Version = fallback.Version
	}
	if upstream.Description == "" {
		upstream.Description = fallback.Description
	}
	if upstream.Thinking == nil {
		upstream.Thinking = fallback.Thinking
	}
	if upstream.InputTokenLimit == nil {
		upstream.InputTokenLimit = fallback.InputTokenLimit
	}
	if upstream.OutputTokenLimit == nil {
		upstream.OutputTokenLimit = fallback.OutputTokenLimit
	}
	if len(upstream.SupportedGenerationMethods) == 0 {
		upstream.SupportedGenerationMethods = fallback.SupportedGenerationMethods
	}
	if len(upstream.SupportedThinkingLevels) == 0 {
		upstream.SupportedThinkingLevels = fallback.SupportedThinkingLevels
	}
	if upstream.Thinking != nil && !*upstream.Thinking {
		upstream.SupportedThinkingLevels = nil
	}
	return upstream
}

func BuildGeminiDiscoveryModels(ctx context.Context, names, groups []string, userGroup string) []dto.GeminiModel {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	channels, err := model.GetGeminiDiscoveryChannels(ctx, names, groups, userGroup)
	if err != nil {
		common.SysError("Gemini model metadata channel lookup failed")
	}
	fetched := make(map[int]map[string]dto.GeminiModel)
	result := make([]dto.GeminiModel, 0, len(names))
	for _, name := range names {
		upstreamName := strings.TrimPrefix(name, "models/")
		var metadata dto.GeminiModel
		if ch := channels[name]; ch != nil {
			var mapping map[string]string
			if common.UnmarshalJsonStr(ch.GetModelMapping(), &mapping) == nil && mapping[upstreamName] != "" {
				upstreamName = strings.TrimPrefix(mapping[upstreamName], "models/")
			}
			models, ok := fetched[ch.Id]
			if !ok && len(fetched) < 8 && ctx.Err() == nil {
				models = fetchGeminiDiscovery(ctx, ch)
				fetched[ch.Id] = models
			}
			metadata = models[upstreamName]
		}
		metadata = MergeGeminiModelMetadata(metadata, GeminiModelFallback(upstreamName))
		// Only expose the authorized gateway ID, never upstream aliases or extra models.
		metadata.Name = "models/" + strings.TrimPrefix(name, "models/")
		metadata.BaseModelId = strings.TrimPrefix(name, "models/")
		if upstreamName != metadata.BaseModelId {
			metadata.DisplayName = metadata.BaseModelId
		}
		result = append(result, metadata)
	}
	return result
}

func fetchGeminiDiscovery(ctx context.Context, ch *model.Channel) map[string]dto.GeminiModel {
	base := strings.TrimRight(ch.GetBaseURL(), "/")
	if base == "" {
		base = constant.ChannelBaseURLs[constant.ChannelTypeGemini]
	}
	key := ""
	// Discovery must not advance a polling key or mutate channel health.
	for i, k := range ch.GetKeys() {
		if ch.ChannelInfo.IsMultiKey {
			if status, ok := ch.ChannelInfo.MultiKeyStatusList[i]; ok && status != common.ChannelStatusEnabled {
				continue
			}
		}
		key = k
		break
	}
	if key == "" {
		return nil
	}
	proxy := ch.GetSetting().Proxy
	fingerprint := fmt.Sprintf("%d:%x", ch.Id, sha256.Sum256([]byte(base+"\x00"+key+"\x00"+proxy)))
	if cached, ok, _ := geminiDiscoveryCache.Get(fingerprint); ok {
		return cached
	}
	done := geminiDiscoveryFetch.DoChan(fingerprint, func() (interface{}, error) {
		if cached, ok, _ := geminiDiscoveryCache.Get(fingerprint); ok {
			return cached, nil
		}
		fetchCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		values, err := fetchGeminiModelPages(fetchCtx, base, key, proxy)
		ttl := 5 * time.Minute
		if err != nil {
			ttl = 30 * time.Second
		}
		geminiDiscoveryCache.SetWithTTL(fingerprint, values, ttl)
		return values, nil
	})
	select {
	case <-ctx.Done():
		return nil
	case res := <-done:
		if res.Val == nil {
			return nil
		}
		return res.Val.(map[string]dto.GeminiModel)
	}
}

func fetchGeminiModelPages(ctx context.Context, base, key, proxy string) (map[string]dto.GeminiModel, error) {
	values := make(map[string]dto.GeminiModel)
	client, err := GetHttpClientWithProxy(proxy)
	if err != nil {
		return values, err
	}
	if client == nil {
		client = http.DefaultClient
	}
	boundedClient := *client
	// Never forward channel credentials to a redirect destination.
	boundedClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	endpoint, err := url.Parse(base + "/v1beta/models")
	if err != nil || endpoint.Host == "" || endpoint.User != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		return values, fmt.Errorf("invalid metadata endpoint")
	}
	pageToken := ""
	seen := make(map[string]bool)
	remaining := int64(2 * 1024 * 1024)
	for page := 0; page < 5; page++ {
		query := endpoint.Query()
		query.Set("pageSize", "1000")
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		endpoint.RawQuery = query.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return values, err
		}
		req.Header.Set("x-goog-api-key", key)
		resp, err := boundedClient.Do(req)
		if err != nil {
			return values, fmt.Errorf("metadata unavailable")
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, remaining+1))
		resp.Body.Close()
		remaining -= int64(len(body))
		if readErr != nil || remaining < 0 || resp.StatusCode != http.StatusOK {
			return values, fmt.Errorf("invalid metadata response")
		}
		var payload struct {
			Models        []dto.GeminiModel `json:"models"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := common.Unmarshal(body, &payload); err != nil {
			return values, fmt.Errorf("invalid metadata JSON")
		}
		for _, m := range payload.Models {
			if m.Name != "" {
				values[strings.TrimPrefix(m.Name, "models/")] = m
			}
		}
		if payload.NextPageToken == "" {
			return values, nil
		}
		if seen[payload.NextPageToken] {
			return values, fmt.Errorf("repeated metadata page")
		}
		seen[payload.NextPageToken] = true
		pageToken = payload.NextPageToken
	}
	return values, fmt.Errorf("metadata page limit")
}
