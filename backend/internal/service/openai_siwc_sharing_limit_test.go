//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

const siwcSharingLimitBody = `{"code":"subscription_sharing_usage_limit_exceeded","message":"The ChatGPT user has reached their Subscription Sharing usage limit. Ask the user to try again after their usage limit resets or use an API key instead.","type":"invalid_request_error"}`

func siwcTestAccount(id int64) *Account {
	return &Account{
		ID:       id,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token": "siwc-at",
			"auth_mode":    OpenAIAuthModeSIWC,
		},
	}
}

func TestOpenAISubscriptionSharingUsageLimitDetection(t *testing.T) {
	require.True(t, IsOpenAISubscriptionSharingUsageLimitError([]byte(siwcSharingLimitBody)))
	require.True(t, IsOpenAISubscriptionSharingUsageLimitError([]byte(`{"error":`+siwcSharingLimitBody+`}`)))
	require.True(t, IsOpenAISubscriptionSharingUsageLimitError([]byte(`{"type":"response.failed","response":{"error":`+siwcSharingLimitBody+`}}`)))
	require.True(t, IsOpenAISubscriptionSharingUsageLimitError([]byte(`{"type":"error","status":400,"error":`+siwcSharingLimitBody+`}`)))
	require.False(t, IsOpenAISubscriptionSharingUsageLimitError([]byte(`{"error":{"type":"invalid_request_error","code":"invalid_value","message":"subscription_sharing_usage_limit_exceeded"}}`)))
	require.False(t, IsOpenAISubscriptionSharingUsageLimitError([]byte(`subscription_sharing_usage_limit_exceeded`)))
}

func TestSIWCSubscriptionSharingUsageLimitFailoverScope(t *testing.T) {
	svc := &OpenAIGatewayService{}
	siwc := siwcTestAccount(981)
	codex := &Account{ID: 982, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "codex-at"}}
	apiKey := &Account{ID: 983, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	body := []byte(siwcSharingLimitBody)
	ordinary := []byte(`{"error":{"type":"invalid_request_error","code":"invalid_value","message":"bad param"}}`)

	require.True(t, svc.shouldFailoverOpenAIUpstreamResponse(siwc, http.StatusBadRequest, "", body))
	require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(codex, http.StatusBadRequest, "", body))
	require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(apiKey, http.StatusBadRequest, "", body))
	require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(siwc, http.StatusBadRequest, "bad param", ordinary))
	require.True(t, shouldFailoverOpenAIPassthroughResponse(siwc, http.StatusBadRequest, body))
	require.False(t, shouldFailoverOpenAIPassthroughResponse(codex, http.StatusBadRequest, body))

	failed := []byte(`{"type":"response.failed","response":{"error":` + siwcSharingLimitBody + `}}`)
	bare := []byte(`{"type":"error","error":` + siwcSharingLimitBody + `}`)
	require.True(t, openAIStreamTerminalShouldFailover(siwc, "response.failed", failed, "limit"))
	require.True(t, openAIStreamTerminalShouldFailover(siwc, "error", bare, "limit"))
	require.False(t, openAIStreamTerminalShouldFailover(codex, "response.failed", failed, "limit"))
	require.False(t, openAIStreamDataStartsClientOutputForAccount(siwc, string(bare), "error"))
	require.True(t, openAIStreamDataStartsClientOutputForAccount(codex, string(bare), "error"))
}

func TestSIWCSubscriptionSharingUsageLimitCooldown(t *testing.T) {
	body := []byte(siwcSharingLimitBody)
	resetBody := []byte(`{"error":{"type":"invalid_request_error","code":"subscription_sharing_usage_limit_exceeded","resets_in_seconds":90}}`)

	newService := func(repo *oauth429RateLimitRepo, settings *mockSettingRepo) *OpenAIGatewayService {
		rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		if settings != nil {
			rateLimits.SetSettingService(NewSettingService(settings, &config.Config{}))
		}
		svc := &OpenAIGatewayService{accountRepo: repo, rateLimitService: rateLimits}
		rateLimits.SetAccountRuntimeBlocker(svc)
		return svc
	}

	t.Run("fallback cooldown", func(t *testing.T) {
		repo := &oauth429RateLimitRepo{}
		svc := newService(repo, nil)
		account := siwcTestAccount(991)
		start := time.Now()

		require.False(t, svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadRequest, http.Header{}, body, "gpt-6-sol"))
		require.Equal(t, 1, repo.setRateLimitedCalls)
		require.WithinDuration(t, start.Add(defaultRateLimit429CooldownSeconds*time.Second), repo.lastRateLimitedUntil, 2*time.Second)
		require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
		require.False(t, svc.shouldRetryOpenAIOAuth429OnSameAccount(account, http.StatusBadRequest, false))
	})

	t.Run("upstream reset", func(t *testing.T) {
		repo := &oauth429RateLimitRepo{}
		svc := newService(repo, nil)
		account := siwcTestAccount(992)
		start := time.Now()

		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadRequest, http.Header{}, resetBody, "gpt-6-sol")
		require.Equal(t, 1, repo.setRateLimitedCalls)
		require.WithinDuration(t, start.Add(90*time.Second), repo.lastRateLimitedUntil, 2*time.Second)
	})

	t.Run("codex account stays untouched", func(t *testing.T) {
		repo := &oauth429RateLimitRepo{}
		svc := newService(repo, nil)
		account := &Account{ID: 993, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadRequest, http.Header{}, body, "gpt-6-sol")
		require.Zero(t, repo.setRateLimitedCalls)
		require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
	})

	t.Run("disabled fallback skips cooldown", func(t *testing.T) {
		repo := &oauth429RateLimitRepo{}
		settings := newMockSettingRepo()
		settings.data[SettingKeyRateLimit429CooldownSettings] = `{"enabled":false,"cooldown_seconds":12}`
		svc := newService(repo, settings)
		account := siwcTestAccount(994)

		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadRequest, http.Header{}, body, "gpt-6-sol")
		require.Zero(t, repo.setRateLimitedCalls)
		require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
	})

	t.Run("stream failure cools before client output", func(t *testing.T) {
		repo := &oauth429RateLimitRepo{}
		svc := newService(repo, nil)
		account := siwcTestAccount(995)
		payload := []byte(`{"type":"response.failed","response":{"error":` + siwcSharingLimitBody + `}}`)

		status, disabled := svc.handleOpenAIStreamTerminalAccountSideEffects(nil, account, payload, "limit", http.Header{}, "gpt-6-sol")
		require.Equal(t, http.StatusBadRequest, status)
		require.False(t, disabled)
		require.Equal(t, 1, repo.setRateLimitedCalls)
		require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
	})
}
