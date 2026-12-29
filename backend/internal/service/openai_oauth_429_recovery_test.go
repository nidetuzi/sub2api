//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func oauth429Account(id int64, accountID, userID string, concurrency int) *Account {
	return &Account{
		ID:          id,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Concurrency: concurrency,
		Credentials: map[string]any{
			"chatgpt_account_id": accountID,
			"chatgpt_user_id":    userID,
			"access_token":       "token",
		},
	}
}

func TestOpenAIOAuth429RecoveryPausesIdentityAndHonorsRetryAfter(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := oauth429Account(11, "acct-1", "user-1", 2)
	headers := http.Header{"Retry-After": []string{"90"}}

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers, []byte(`{"error":{"code":"rate_limit_exceeded"}}`), "gpt-6.3-astra")

	require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-6.3-astra"))
	require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-5.4"))
	require.False(t, svc.shouldRetryOpenAIOAuth429OnSameAccountWithResponse(account, http.StatusTooManyRequests, false, headers, nil))

	state := svc.openaiOAuth429Recovery[openAIOAuth429StateKey(openAIOAuth429IdentityKey(account), "gpt-6.3-astra")]
	require.WithinDuration(t, time.Now().Add(90*time.Second), state.PausedUntil, 2*time.Second)
}

func TestOpenAIOAuth429RecoverySharesPauseAcrossDuplicateRecords(t *testing.T) {
	svc := &OpenAIGatewayService{}
	first := oauth429Account(96862, "acct-shared", "user-shared", 2)
	second := oauth429Account(96863, "acct-shared", "user-shared", 2)

	svc.handleOpenAIAccountUpstreamError(context.Background(), first, http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"code":"rate_limit_exceeded"}}`), "gpt-6.3-astra")

	require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(second, "gpt-6.3-astra"))
	require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(second, "gpt-5.4"))
}

func TestOpenAIOAuth429RecoveryAllowsOneProbeAfterPause(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := oauth429Account(21, "acct-probe", "user-probe", 2)
	identity := openAIOAuth429IdentityKey(account)
	key := openAIOAuth429StateKey(identity, "gpt-6.3-astra")
	svc.openaiOAuth429Recovery = map[string]openAIOAuth429RecoveryState{
		key: {PausedUntil: time.Now().Add(-time.Second), UpdatedAt: time.Now().Add(-time.Minute)},
	}

	require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-6.3-astra"))
	first, err := svc.beginOpenAIOAuth429Probe(account, "gpt-6.3-astra")
	require.NoError(t, err)
	require.True(t, first.claimed)
	require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-6.3-astra"))

	_, err = svc.beginOpenAIOAuth429Probe(account, "gpt-6.3-astra")
	require.Error(t, err)

	first.finish(nil)
	require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-6.3-astra"))
}

func TestOpenAIOAuth429RecoveryQuotaPauseIsAccountWide(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := oauth429Account(31, "acct-quota", "user-quota", 2)
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "3600")
	headers.Set("x-codex-primary-window-minutes", "300")

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers, []byte(`{"error":{"code":"rate_limit_exceeded"}}`), "gpt-6.3-astra")

	require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-5.4"))
	require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, ""))
}

func TestOpenAIOAuth429RecoveryKeepsFirstPauseWhenConcurrent429Arrives(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := oauth429Account(41, "acct-stack", "user-stack", 2)
	first := http.Header{"Retry-After": []string{"90"}}
	second := http.Header{"Retry-After": []string{"5"}}

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, first, []byte(`{"error":{"code":"rate_limit_exceeded"}}`), "gpt-6.3-astra")
	stateKey := openAIOAuth429StateKey(openAIOAuth429IdentityKey(account), "gpt-6.3-astra")
	firstUntil := svc.openaiOAuth429Recovery[stateKey].PausedUntil

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, second, []byte(`{"error":{"code":"rate_limit_exceeded"}}`), "gpt-6.3-astra")
	require.Equal(t, firstUntil, svc.openaiOAuth429Recovery[stateKey].PausedUntil)
}

func TestOpenAIOAuth429CapacityBurstPausesIdentityModel(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := oauth429Account(51, "acct-cap", "user-cap", 2)
	body := []byte(`{"error":{"code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later."}}`)

	for i := 0; i < 2; i++ {
		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, http.Header{}, body, "gpt-6.3-astra")
		require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-6.3-astra"))
	}
	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, http.Header{}, body, "gpt-6.3-astra")
	require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-6.3-astra"))
	require.False(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-5.4"))
}

func TestOpenAIOAuth429RecoverySnapshotKeepsSharedIdentity(t *testing.T) {
	full := oauth429Account(96862, "acct-shared", "user-shared", 2)
	sibling := oauth429Account(96863, "acct-shared", "user-shared", 2)
	snapshot := oauth429Account(96863, "acct-shared", "user-shared", 2)
	repo := &oauth429IdentityRepo{accounts: []Account{*full, *sibling}}
	svc := &OpenAIGatewayService{accountRepo: repo}

	svc.handleOpenAIAccountUpstreamError(context.Background(), full, http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"code":"rate_limit_exceeded"}}`), "gpt-6.3-astra")

	require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(snapshot, "gpt-6.3-astra"))
	require.Equal(t, []int64{96862}, svc.OpenAIOAuth429SiblingAccountIDs(context.Background(), sibling))
}

func TestOpenAIOAuth429RecoveryResolvesLocalSnapshotThroughIndex(t *testing.T) {
	full := &Account{
		ID: 71, Platform: PlatformOpenAI, Type: AccountTypeSetupToken, Concurrency: 1,
		Credentials: map[string]any{"access_token": "setup-secret"},
	}
	snapshot := &Account{ID: 71, Platform: PlatformOpenAI, Type: AccountTypeSetupToken, Concurrency: 1}
	repo := &oauth429IdentityRepo{accounts: []Account{*full}}
	svc := &OpenAIGatewayService{accountRepo: repo}

	svc.handleOpenAIAccountUpstreamError(context.Background(), full, http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"code":"rate_limit_exceeded"}}`), "gpt-6.3-astra")

	require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(snapshot, "gpt-6.3-astra"))
}

func TestOpenAIOAuth429RecoveryKillSwitchRestoresSameAccountRetry(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{DisableOpenAIOAuth429Recovery: true}}}
	account := oauth429Account(61, "acct-legacy", "user-legacy", 2)

	require.True(t, svc.shouldRetryOpenAIOAuth429OnSameAccount(account, http.StatusTooManyRequests, false))
	svc.markOpenAIOAuth429RateLimited(context.Background(), account, http.Header{}, []byte(`{"error":{"code":"rate_limit_exceeded"}}`), "gpt-6.3-astra")
	require.True(t, svc.shouldRetryOpenAIOAuth429OnSameAccount(account, http.StatusTooManyRequests, false))
	require.Empty(t, svc.openaiOAuth429Recovery)
}

type oauth429IdentityRepo struct {
	mockAccountRepoForGemini
	accounts []Account
}

func (r *oauth429IdentityRepo) ListByPlatform(context.Context, string) ([]Account, error) {
	return r.accounts, nil
}

func TestOpenAIOAuth429IdentityConcurrencyLimitUsesMaxMember(t *testing.T) {
	require.Equal(t, 2, openAIOAuth429IdentityConcurrencyLimit([]openAIOAuth429IdentityMember{
		{ID: 1, Concurrency: 2},
		{ID: 2, Concurrency: 2},
		{ID: 3, Concurrency: 2},
	}))
}

func TestOpenAIOAuth429ProbeFailureExtendsPause(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := oauth429Account(81, "acct-probe-fail", "user-probe-fail", 2)
	identity := openAIOAuth429IdentityKey(account)
	key := openAIOAuth429StateKey(identity, "gpt-6.3-astra")
	svc.openaiOAuth429Recovery = map[string]openAIOAuth429RecoveryState{
		key: {PausedUntil: time.Now().Add(-time.Second), UpdatedAt: time.Now().Add(-time.Minute)},
	}

	probe, err := svc.beginOpenAIOAuth429Probe(account, "gpt-6.3-astra")
	require.NoError(t, err)
	require.True(t, probe.claimed)

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"code":"rate_limit_exceeded"}}`), "gpt-6.3-astra")
	probe.finish(errors.New("probe failed"))

	state := svc.openaiOAuth429Recovery[key]
	require.Equal(t, 1, state.BackoffLevel)
	require.WithinDuration(t, time.Now().Add(60*time.Second), state.PausedUntil, 2*time.Second)
	require.True(t, svc.isOpenAIAccountRequestRuntimeBlocked(account, "gpt-6.3-astra"))
}

type oauthIdentityAdminRepo struct {
	mockAccountRepoForGemini
	accounts []Account
	created  int
	bound    []int64
}

func (r *oauthIdentityAdminRepo) ListByPlatform(context.Context, string) ([]Account, error) {
	return append([]Account(nil), r.accounts...), nil
}

func (r *oauthIdentityAdminRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			copy := r.accounts[i]
			return &copy, nil
		}
	}
	return nil, errors.New("account not found")
}

func (r *oauthIdentityAdminRepo) Update(_ context.Context, account *Account) error {
	for i := range r.accounts {
		if r.accounts[i].ID == account.ID {
			r.accounts[i] = *account
			return nil
		}
	}
	return errors.New("account not found")
}

func (r *oauthIdentityAdminRepo) Create(_ context.Context, account *Account) error {
	r.created++
	account.ID = int64(9000 + r.created)
	r.accounts = append(r.accounts, *account)
	return nil
}

func (r *oauthIdentityAdminRepo) BindGroups(_ context.Context, _ int64, groupIDs []int64) error {
	r.bound = append(r.bound, groupIDs...)
	return nil
}

func TestCreateOpenAIOAuthAccountReusesExistingIdentity(t *testing.T) {
	existing := oauth429Account(96862, "acct-reuse", "user-reuse", 2)
	existing.Name = "existing"
	existing.Status = StatusActive
	repo := &oauthIdentityAdminRepo{accounts: []Account{*existing}}
	svc := &adminServiceImpl{accountRepo: repo}

	created, err := svc.CreateAccount(context.Background(), &CreateAccountInput{
		Name:                  "duplicate",
		Platform:              PlatformOpenAI,
		Type:                  AccountTypeOAuth,
		Credentials:           map[string]any{"access_token": "new-token", "chatgpt_account_id": "acct-reuse", "chatgpt_user_id": "user-reuse"},
		GroupIDs:              []int64{7},
		SkipMixedChannelCheck: true,
		SkipDefaultGroupBind:  true,
	})
	require.NoError(t, err)
	require.Equal(t, int64(96862), created.ID)
	require.Equal(t, 0, repo.created)
	require.Equal(t, "new-token", created.Credentials["access_token"])
	require.Equal(t, []int64{7}, repo.bound)
}

func TestListOpenAIOAuthDuplicateIdentitiesGroupsSharedLogins(t *testing.T) {
	first := oauth429Account(1, "shared", "user", 2)
	first.Status = StatusActive
	second := oauth429Account(2, "shared", "user", 2)
	second.Status = StatusActive
	other := oauth429Account(3, "other", "user", 2)
	other.Status = StatusActive
	repo := &oauthIdentityAdminRepo{accounts: []Account{*first, *second, *other}}
	svc := &adminServiceImpl{accountRepo: repo}

	items, err := svc.ListOpenAIOAuthDuplicateIdentities(context.Background())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "chatgpt:shared:user:user", items[0].Identity)
	require.ElementsMatch(t, []int64{1, 2}, items[0].AccountIDs)
}
