package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeminiDiscoveryUpstreamPaginationAndCache(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if strings.HasPrefix(r.URL.Path, "/invalid") {
			assert.Equal(t, "new-key", r.Header.Get("x-goog-api-key"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		assert.Equal(t, "enabled-key", r.Header.Get("x-goog-api-key"))
		assert.Empty(t, r.URL.Query().Get("key"))
		assert.Equal(t, "/v1beta/models", r.URL.Path)
		if r.URL.Query().Get("pageToken") == "opaque +/&" {
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-4-carbon","thinking":true}]}`))
		} else {
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-4-neon","thinking":false,"inputTokenLimit":123,"temperature":0}],"nextPageToken":"opaque +/&"}`))
		}
	}))
	defer server.Close()
	ch := &model.Channel{Id: 101, Key: "disabled-key\nenabled-key", BaseURL: &server.URL, ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeyStatusList: map[int]int{0: 2}}}
	first := fetchGeminiDiscovery(context.Background(), ch)
	require.Len(t, first, 2)
	require.NotNil(t, first["gemini-4-neon"].Thinking)
	assert.False(t, *first["gemini-4-neon"].Thinking)
	merged := MergeGeminiModelMetadata(first["gemini-4-neon"], GeminiModelFallback("gemini-4-neon"))
	assert.False(t, *merged.Thinking)
	assert.Empty(t, merged.SupportedThinkingLevels)
	assert.Equal(t, 123, *merged.InputTokenLimit)
	assert.Equal(t, 65536, *merged.OutputTokenLimit)
	assert.Zero(t, *merged.Temperature)
	assert.Equal(t, first, fetchGeminiDiscovery(context.Background(), ch))
	assert.Equal(t, int32(2), requests.Load())
	ch.Key = "new-key"
	// Key changes cannot reuse metadata fetched with the old credential.
	ch.ChannelInfo = model.ChannelInfo{}
	ch.BaseURL = common.GetPointer(server.URL + "/invalid")
	_ = fetchGeminiDiscovery(context.Background(), ch)
	assert.Greater(t, requests.Load(), int32(2))
}

func TestGeminiDiscoveryFailureBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"failure", `{"error":"private diagnostic"}`, 500},
		{"malformed", `not JSON`, 200},
		{"wrong type", `{"models":[{"name":"models/gemini-4-neon","thinking":"yes"}]}`, 200},
		{"too large", strings.Repeat(" ", 2*1024*1024+1), 200},
		{"repeated page", `{"models":[],"nextPageToken":"same"}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			_, err := fetchGeminiModelPages(context.Background(), server.URL, "secret", "")
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "secret")
			assert.NotContains(t, err.Error(), "private diagnostic")
		})
	}
}

func TestGeminiDiscoveryDoesNotFollowRedirects(t *testing.T) {
	var destinationCalls atomic.Int32
	dest := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { destinationCalls.Add(1) }))
	defer dest.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dest.URL, http.StatusFound) }))
	defer source.Close()
	_, err := fetchGeminiModelPages(context.Background(), source.URL, "secret", "")
	require.Error(t, err)
	assert.Zero(t, destinationCalls.Load())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = fetchGeminiModelPages(ctx, source.URL, "secret", "")
	require.Error(t, err)
}

func TestGeminiDiscoveryCachesFailuresWithoutChangingKeyState(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	ch := &model.Channel{Id: 102, Key: "key", BaseURL: &server.URL}
	before := ch.ChannelInfo
	assert.Empty(t, fetchGeminiDiscovery(context.Background(), ch))
	assert.Empty(t, fetchGeminiDiscovery(context.Background(), ch))
	assert.Equal(t, int32(1), calls.Load())
	assert.Equal(t, before, ch.ChannelInfo)
}

func TestGeminiDiscoveryFallbackUnknownDoesNotInventCapabilities(t *testing.T) {
	for _, name := range []string{"gemini-4-neon-unreviewed", "custom", "gemini-4-neon-high"} {
		m := GeminiModelFallback(name)
		assert.Nil(t, m.Thinking)
		assert.Nil(t, m.InputTokenLimit)
		assert.Empty(t, m.SupportedThinkingLevels)
	}
	m := MergeGeminiModelMetadata(dto.GeminiModel{Thinking: common.GetPointer(true), SupportedThinkingLevels: []string{"low"}}, GeminiModelFallback("gemini-4-neon"))
	assert.Equal(t, []string{"low"}, m.SupportedThinkingLevels)
}
