package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// OpenAIOAuth429Store shares identity pause and probe state across instances.
// The service package depends on this interface so it does not import go-redis.
type OpenAIOAuth429Store interface {
	Save(ctx context.Context, key string, payload []byte, ttl time.Duration) error
	Load(ctx context.Context, key string) ([]byte, error)
	Delete(ctx context.Context, keys ...string) error
	Claim(ctx context.Context, key, holder string, ttl time.Duration) (bool, error)
}

func listOpenAIAccountsByPlatform(repo AccountRepository, ctx context.Context) (accounts []Account, err error) {
	if repo == nil {
		return nil, nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			accounts = nil
			err = fmt.Errorf("list openai accounts by platform: %v", recovered)
		}
	}()
	return repo.ListByPlatform(ctx, PlatformOpenAI)
}

const (
	openAIOAuth429ScopeAccount          = "*"
	openAIOAuth429DefaultPause          = 30 * time.Second
	openAIOAuth429MinHintPause          = time.Second
	openAIOAuth429ProbeLease            = 15 * time.Minute
	openAIOAuth429IdentityIndexTTL      = 5 * time.Second
	openAIOAuth429CapacityBurstWindow   = 30 * time.Second
	openAIOAuth429CapacityBurstLimit    = 3
	openAIOAuth429RecoveryRedisPrefix   = "openai:oauth429:v1:"
	openAIOAuth429ProbeRedisPrefix      = "openai:oauth429:probe:v1:"
	openAIOAuth429IdentitySlotNamespace = "openai-oauth-identity:"
)

var openAIOAuth429ProbeBackoff = []time.Duration{
	60 * time.Second,
	120 * time.Second,
	240 * time.Second,
	5 * time.Minute,
}

type openAIOAuth429RecoveryState struct {
	PausedUntil  time.Time `json:"paused_until"`
	BackoffLevel int       `json:"backoff_level"`
	ProbeHolder  string    `json:"probe_holder,omitempty"`
	ProbeUntil   time.Time `json:"probe_until,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type openAIOAuth429IdentityMember struct {
	ID          int64
	Concurrency int
}

type openAIOAuth429IdentityIndex struct {
	loadedAt   time.Time
	byIdentity map[string][]openAIOAuth429IdentityMember
	byAccount  map[int64]string
}

type openAIOAuth429Probe struct {
	service  *OpenAIGatewayService
	account  *Account
	model    string
	holder   string
	claimed  bool
	released bool
}

func (s *OpenAIGatewayService) SetOpenAIOAuth429Store(store OpenAIOAuth429Store) {
	if s == nil {
		return
	}
	s.openaiOAuth429Store = store
}

func (s *OpenAIGatewayService) openAIOAuth429RecoveryEnabled() bool {
	if s == nil {
		return false
	}
	if s.cfg != nil && s.cfg.Gateway.DisableOpenAIOAuth429Recovery {
		return false
	}
	return true
}

func (s *OpenAIGatewayService) openAIOAuth429RecoveryApplies(account *Account) bool {
	return s.openAIOAuth429RecoveryEnabled() && isOpenAIOAuthAccount(account) && !account.IsShadow()
}

func openAIOAuth429IdentityKey(account *Account) string {
	if account == nil {
		return ""
	}
	if ns := codexAccountIdentityNamespace(account); ns != "" {
		return ns
	}
	if account.ID > 0 {
		return "local:" + strconv.FormatInt(account.ID, 10)
	}
	return ""
}

func openAIOAuth429ModelScope(model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return openAIOAuth429ScopeAccount
	}
	return model
}

func openAIOAuth429StateKey(identity, scope string) string {
	return identity + "\n" + scope
}

func isOpenAICapacity429Body(body []byte) bool {
	if isOpenAIRequestScopedCapacityShed("", body) {
		return true
	}
	for _, path := range []string{"error.code", "code", "response.error.code", "error.type", "type"} {
		code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, path).String()))
		switch code {
		case "turn_rate_limit_exceeded", "model_at_capacity", "model_is_at_capacity":
			return true
		}
	}
	return false
}

func (s *OpenAIGatewayService) openAIOAuth429FallbackPause(ctx context.Context) time.Duration {
	if s != nil && s.rateLimitService != nil && s.rateLimitService.settingService != nil {
		settings, err := s.rateLimitService.settingService.GetRateLimit429CooldownSettings(ctx)
		if err == nil && settings != nil && settings.Enabled && settings.CooldownSeconds > 0 {
			return time.Duration(clampRateLimit429CooldownSeconds(settings.CooldownSeconds)) * time.Second
		}
	}
	return openAIOAuth429DefaultPause
}

func openAIOAuth429HintPause(headers http.Header, body []byte, now time.Time) (time.Duration, bool) {
	if delay, ok := parseUpstreamRetryAfterDelay(headers, body); ok && delay > 0 {
		if delay < openAIOAuth429MinHintPause {
			delay = openAIOAuth429MinHintPause
		}
		return delay, true
	}
	if resetAt := parseRetryAfterResetTime(headers, now); resetAt != nil && resetAt.After(now) {
		delay := resetAt.Sub(now)
		if delay < openAIOAuth429MinHintPause {
			delay = openAIOAuth429MinHintPause
		}
		return delay, true
	}
	return 0, false
}

func openAIOAuth429ProbePause(level int) time.Duration {
	if level < 0 {
		level = 0
	}
	if level >= len(openAIOAuth429ProbeBackoff) {
		return openAIOAuth429ProbeBackoff[len(openAIOAuth429ProbeBackoff)-1]
	}
	return openAIOAuth429ProbeBackoff[level]
}

func (s *OpenAIGatewayService) recordOpenAIOAuth429Recovery(ctx context.Context, account *Account, headers http.Header, body []byte, model string, disposition openAIOAuth429Disposition, resetAt *time.Time) {
	if !s.openAIOAuth429RecoveryApplies(account) {
		return
	}
	identity := s.openAIOAuth429IdentityForAccount(ctx, account)
	if identity == "" {
		return
	}
	scope := openAIOAuth429ModelScope(model)
	accountWide := false
	switch disposition {
	case openAIOAuth429Quota5h, openAIOAuth429Quota7d, openAIOAuth429QuotaReset, openAIOAuth429UsageLimit:
		scope = openAIOAuth429ScopeAccount
		accountWide = true
	}
	now := time.Now()
	pause := s.openAIOAuth429PauseDuration(ctx, headers, body, disposition, resetAt, now)
	probeFailure := s.openAIOAuth429ScopeRecovering(identity, scope, now)
	s.storeOpenAIOAuth429Pause(ctx, identity, scope, pause, now, probeFailure)
	if accountWide {
		s.BlockAccountScheduling(account, now.Add(pause), "429")
	}
	slog.Info("openai_oauth_429_recovery_paused",
		"account_id", account.ID,
		"identity", identity,
		"scope", scope,
		"pause_ms", pause.Milliseconds(),
		"account_wide", accountWide,
	)
}

func (s *OpenAIGatewayService) openAIOAuth429PauseDuration(ctx context.Context, headers http.Header, body []byte, disposition openAIOAuth429Disposition, resetAt *time.Time, now time.Time) time.Duration {
	if resetAt != nil && resetAt.After(now) {
		return resetAt.Sub(now)
	}
	if disposition == openAIOAuth429UsageLimit || disposition == openAIOAuth429Quota5h || disposition == openAIOAuth429Quota7d || disposition == openAIOAuth429QuotaReset {
		return s.openAIOAuth429FallbackPause(ctx)
	}
	if hint, ok := openAIOAuth429HintPause(headers, body, now); ok {
		return hint
	}
	return s.openAIOAuth429FallbackPause(ctx)
}

func (s *OpenAIGatewayService) noteOpenAIOAuth429Capacity(ctx context.Context, account *Account, headers http.Header, body []byte, model string) {
	if !s.openAIOAuth429RecoveryApplies(account) || !isOpenAICapacity429Body(body) {
		return
	}
	identity := s.openAIOAuth429IdentityForAccount(ctx, account)
	scope := openAIOAuth429ModelScope(model)
	if identity == "" {
		return
	}
	now := time.Now()
	key := openAIOAuth429StateKey(identity, scope)
	s.openaiOAuth429CapacityMu.Lock()
	if s.openaiOAuth429CapacityHits == nil {
		s.openaiOAuth429CapacityHits = make(map[string][]time.Time)
	}
	hits := s.openaiOAuth429CapacityHits[key]
	kept := hits[:0]
	for _, hit := range hits {
		if now.Sub(hit) <= openAIOAuth429CapacityBurstWindow {
			kept = append(kept, hit)
		}
	}
	kept = append(kept, now)
	s.openaiOAuth429CapacityHits[key] = kept
	count := len(kept)
	s.openaiOAuth429CapacityMu.Unlock()
	if count < openAIOAuth429CapacityBurstLimit {
		return
	}
	pause := s.openAIOAuth429PauseDuration(ctx, headers, body, openAIOAuth429Transient, nil, now)
	s.storeOpenAIOAuth429Pause(ctx, identity, scope, pause, now, false)
}

func (s *OpenAIGatewayService) storeOpenAIOAuth429Pause(ctx context.Context, identity, scope string, pause time.Duration, now time.Time, probeFailure bool) {
	if pause <= 0 {
		pause = openAIOAuth429DefaultPause
	}
	key := openAIOAuth429StateKey(identity, scope)
	s.openaiOAuth429RecoveryMu.Lock()
	defer s.openaiOAuth429RecoveryMu.Unlock()
	if s.openaiOAuth429Recovery == nil {
		s.openaiOAuth429Recovery = make(map[string]openAIOAuth429RecoveryState)
	}
	state := s.loadOpenAIOAuth429StateLocked(ctx, key)
	if state.PausedUntil.After(now) && !probeFailure {
		return
	}
	if probeFailure {
		state.BackoffLevel++
		probePause := openAIOAuth429ProbePause(state.BackoffLevel - 1)
		if probePause > pause {
			pause = probePause
		}
	}
	state.PausedUntil = now.Add(pause)
	state.ProbeHolder = ""
	state.ProbeUntil = time.Time{}
	state.UpdatedAt = now
	s.openaiOAuth429Recovery[key] = state
	s.saveOpenAIOAuth429StateRedis(ctx, key, state)
}

func (s *OpenAIGatewayService) openAIOAuth429RecoveryBlocks(account *Account, requestedModel string) bool {
	if !s.openAIOAuth429RecoveryApplies(account) {
		return false
	}
	identity := s.openAIOAuth429ResolvedIdentity(account)
	if identity == "" {
		return false
	}
	now := time.Now()
	scopes := []string{openAIOAuth429ScopeAccount}
	if model := strings.TrimSpace(requestedModel); model != "" {
		scopes = append(scopes, canonicalOpenAIAccountSchedulingModel(account, model), model)
	} else {
		scopes = append(scopes, s.openAIOAuth429KnownScopes(identity)...)
	}
	seen := make(map[string]struct{}, len(scopes))
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if _, ok := seen[scope]; ok {
			continue
		}
		seen[scope] = struct{}{}
		if s.openAIOAuth429ScopeBlocks(identity, scope, now) {
			return true
		}
	}
	return false
}

func (s *OpenAIGatewayService) openAIOAuth429KnownScopes(identity string) []string {
	s.openaiOAuth429RecoveryMu.Lock()
	defer s.openaiOAuth429RecoveryMu.Unlock()
	prefix := identity + "\n"
	scopes := make([]string, 0)
	for key := range s.openaiOAuth429Recovery {
		if strings.HasPrefix(key, prefix) {
			scopes = append(scopes, strings.TrimPrefix(key, prefix))
		}
	}
	return scopes
}

func (s *OpenAIGatewayService) openAIOAuth429ScopeRecovering(identity, scope string, now time.Time) bool {
	key := openAIOAuth429StateKey(identity, scope)
	s.openaiOAuth429RecoveryMu.Lock()
	defer s.openaiOAuth429RecoveryMu.Unlock()
	state := s.loadOpenAIOAuth429StateLocked(context.Background(), key)
	if state.PausedUntil.IsZero() || state.PausedUntil.After(now) {
		return false
	}
	return true
}

func (s *OpenAIGatewayService) openAIOAuth429ScopeBlocks(identity, scope string, now time.Time) bool {
	key := openAIOAuth429StateKey(identity, scope)
	s.openaiOAuth429RecoveryMu.Lock()
	defer s.openaiOAuth429RecoveryMu.Unlock()
	state := s.loadOpenAIOAuth429StateLocked(context.Background(), key)
	if state.PausedUntil.After(now) {
		return true
	}
	if state.PausedUntil.IsZero() && state.ProbeHolder == "" {
		return false
	}
	if state.ProbeHolder != "" && state.ProbeUntil.After(now) {
		return true
	}
	return false
}

func (s *OpenAIGatewayService) beginOpenAIOAuth429Probe(account *Account, model string) (*openAIOAuth429Probe, error) {
	probe := &openAIOAuth429Probe{service: s, account: account, model: canonicalOpenAIAccountSchedulingModel(account, model)}
	if !s.openAIOAuth429RecoveryApplies(account) {
		return probe, nil
	}
	identity := s.openAIOAuth429ResolvedIdentity(account)
	if identity == "" {
		return probe, nil
	}
	now := time.Now()
	scopes := []string{openAIOAuth429ScopeAccount, openAIOAuth429ModelScope(probe.model)}
	holder := fmt.Sprintf("%d-%d", account.ID, now.UnixNano())
	for _, scope := range scopes {
		key := openAIOAuth429StateKey(identity, scope)
		s.openaiOAuth429RecoveryMu.Lock()
		state := s.loadOpenAIOAuth429StateLocked(context.Background(), key)
		paused := state.PausedUntil.After(now)
		recovering := !state.PausedUntil.IsZero() && !paused
		probeBusy := state.ProbeHolder != "" && state.ProbeUntil.After(now)
		if paused || (recovering && probeBusy) {
			s.openaiOAuth429RecoveryMu.Unlock()
			return nil, newOpenAIOAuth429ProbeBusyError(state.PausedUntil, now)
		}
		if recovering {
			if !s.claimOpenAIOAuth429ProbeRedis(key, holder) {
				s.openaiOAuth429RecoveryMu.Unlock()
				return nil, newOpenAIOAuth429ProbeBusyError(now.Add(openAIOAuth429DefaultPause), now)
			}
			state.ProbeHolder = holder
			state.ProbeUntil = now.Add(openAIOAuth429ProbeLease)
			state.UpdatedAt = now
			if s.openaiOAuth429Recovery == nil {
				s.openaiOAuth429Recovery = make(map[string]openAIOAuth429RecoveryState)
			}
			s.openaiOAuth429Recovery[key] = state
			s.saveOpenAIOAuth429StateRedis(context.Background(), key, state)
			probe.claimed = true
			probe.holder = holder
		}
		s.openaiOAuth429RecoveryMu.Unlock()
	}
	return probe, nil
}

func (p *openAIOAuth429Probe) finish(err error) {
	if p == nil || p.service == nil || p.released {
		return
	}
	p.released = true
	if !p.claimed || !p.service.openAIOAuth429RecoveryApplies(p.account) {
		return
	}
	identity := p.service.openAIOAuth429ResolvedIdentity(p.account)
	now := time.Now()
	scopes := []string{openAIOAuth429ScopeAccount, openAIOAuth429ModelScope(p.model)}
	for _, scope := range scopes {
		key := openAIOAuth429StateKey(identity, scope)
		p.service.openaiOAuth429RecoveryMu.Lock()
		state := p.service.loadOpenAIOAuth429StateLocked(context.Background(), key)
		if state.ProbeHolder != p.holder {
			p.service.openaiOAuth429RecoveryMu.Unlock()
			continue
		}
		if err == nil {
			delete(p.service.openaiOAuth429Recovery, key)
			p.service.deleteOpenAIOAuth429StateRedis(key)
			p.service.openaiOAuth429RecoveryMu.Unlock()
			continue
		}
		state.ProbeHolder = ""
		state.ProbeUntil = time.Time{}
		state.UpdatedAt = now
		p.service.openaiOAuth429Recovery[key] = state
		p.service.saveOpenAIOAuth429StateRedis(context.Background(), key, state)
		p.service.openaiOAuth429RecoveryMu.Unlock()
	}
}

func newOpenAIOAuth429ProbeBusyError(pausedUntil time.Time, now time.Time) *UpstreamFailoverError {
	retryAfter := pausedUntil.Sub(now)
	if retryAfter < time.Second {
		retryAfter = time.Second
	}
	return &UpstreamFailoverError{
		StatusCode:             http.StatusTooManyRequests,
		RetryableOnSameAccount: false,
		NextAccountAction:      NextAccountRetry,
		Scope:                  GatewayFailureScopeAccount,
		ClientStatusCode:       http.StatusTooManyRequests,
		ClientMessage:          "upstream rate limited, retry later",
		UpstreamRetryAfter:     retryAfter,
	}
}

func (s *OpenAIGatewayService) deferOpenAIOAuth429AccountCooldown(account *Account, headers http.Header, body []byte) bool {
	if !s.openAIOAuth429RecoveryApplies(account) {
		return false
	}
	disposition, _ := classifyOpenAIOAuth429(headers, body)
	return disposition == openAIOAuth429Transient
}

func (s *OpenAIGatewayService) loadOpenAIOAuth429StateLocked(ctx context.Context, key string) openAIOAuth429RecoveryState {
	if state, ok := s.openaiOAuth429Recovery[key]; ok {
		return state
	}
	state, ok := s.loadOpenAIOAuth429StateRedis(ctx, key)
	if !ok {
		return openAIOAuth429RecoveryState{}
	}
	if s.openaiOAuth429Recovery == nil {
		s.openaiOAuth429Recovery = make(map[string]openAIOAuth429RecoveryState)
	}
	s.openaiOAuth429Recovery[key] = state
	return state
}

func (s *OpenAIGatewayService) saveOpenAIOAuth429StateRedis(ctx context.Context, key string, state openAIOAuth429RecoveryState) {
	if s == nil || s.openaiOAuth429Store == nil {
		return
	}
	payload, err := json.Marshal(state)
	if err != nil {
		return
	}
	ttl := time.Until(state.PausedUntil)
	if state.ProbeUntil.After(state.PausedUntil) {
		ttl = time.Until(state.ProbeUntil)
	}
	if ttl < time.Minute {
		ttl = time.Minute
	}
	if err := s.openaiOAuth429Store.Save(ctx, openAIOAuth429RecoveryRedisPrefix+key, payload, ttl); err != nil {
		slog.Warn("openai_oauth_429_recovery_redis_save_failed", "error", err)
	}
}

func (s *OpenAIGatewayService) loadOpenAIOAuth429StateRedis(ctx context.Context, key string) (openAIOAuth429RecoveryState, bool) {
	if s == nil || s.openaiOAuth429Store == nil {
		return openAIOAuth429RecoveryState{}, false
	}
	payload, err := s.openaiOAuth429Store.Load(ctx, openAIOAuth429RecoveryRedisPrefix+key)
	if err != nil || len(payload) == 0 {
		return openAIOAuth429RecoveryState{}, false
	}
	var state openAIOAuth429RecoveryState
	if json.Unmarshal(payload, &state) != nil {
		return openAIOAuth429RecoveryState{}, false
	}
	return state, true
}

func (s *OpenAIGatewayService) deleteOpenAIOAuth429StateRedis(key string) {
	if s == nil || s.openaiOAuth429Store == nil {
		return
	}
	if err := s.openaiOAuth429Store.Delete(context.Background(), openAIOAuth429RecoveryRedisPrefix+key, openAIOAuth429ProbeRedisPrefix+key); err != nil {
		slog.Warn("openai_oauth_429_recovery_redis_delete_failed", "error", err)
	}
}

func (s *OpenAIGatewayService) claimOpenAIOAuth429ProbeRedis(key, holder string) bool {
	if s == nil || s.openaiOAuth429Store == nil {
		return true
	}
	ok, err := s.openaiOAuth429Store.Claim(context.Background(), openAIOAuth429ProbeRedisPrefix+key, holder, openAIOAuth429ProbeLease)
	if err != nil {
		slog.Warn("openai_oauth_429_probe_redis_claim_failed", "error", err)
		return true
	}
	return ok
}

func (s *OpenAIGatewayService) refreshOpenAIOAuth429IdentityIndex(ctx context.Context) {
	if s == nil || s.accountRepo == nil {
		return
	}
	s.openaiOAuth429IdentityMu.Lock()
	defer s.openaiOAuth429IdentityMu.Unlock()
	if s.openaiOAuth429IdentityIndex != nil && time.Since(s.openaiOAuth429IdentityIndex.loadedAt) < openAIOAuth429IdentityIndexTTL {
		return
	}
	accounts, err := listOpenAIAccountsByPlatform(s.accountRepo, ctx)
	if err != nil {
		slog.Warn("openai_oauth_429_identity_index_failed", "error", err)
		return
	}
	index := &openAIOAuth429IdentityIndex{
		loadedAt:   time.Now(),
		byIdentity: make(map[string][]openAIOAuth429IdentityMember),
		byAccount:  make(map[int64]string),
	}
	for i := range accounts {
		account := accounts[i]
		if !account.IsOpenAIOAuthLike() || account.IsShadow() {
			continue
		}
		identity := openAIOAuth429IdentityKey(&account)
		if identity == "" {
			continue
		}
		index.byAccount[account.ID] = identity
		index.byIdentity[identity] = append(index.byIdentity[identity], openAIOAuth429IdentityMember{ID: account.ID, Concurrency: account.Concurrency})
	}
	s.openaiOAuth429IdentityIndex = index
}

func (s *OpenAIGatewayService) openAIOAuth429IdentityForAccount(ctx context.Context, account *Account) string {
	if account == nil {
		return ""
	}
	if identity := openAIOAuth429IdentityKey(account); identity != "" && !strings.HasPrefix(identity, "local:") {
		return identity
	}
	// Setup-token snapshots drop the bearer secret, so fall back to the index.
	if s != nil && account.ID > 0 {
		s.refreshOpenAIOAuth429IdentityIndex(ctx)
		s.openaiOAuth429IdentityMu.Lock()
		if s.openaiOAuth429IdentityIndex != nil {
			if identity := s.openaiOAuth429IdentityIndex.byAccount[account.ID]; identity != "" {
				s.openaiOAuth429IdentityMu.Unlock()
				return identity
			}
		}
		s.openaiOAuth429IdentityMu.Unlock()
	}
	return openAIOAuth429IdentityKey(account)
}

func (s *OpenAIGatewayService) openAIOAuth429ResolvedIdentity(account *Account) string {
	if s == nil {
		return openAIOAuth429IdentityKey(account)
	}
	return s.openAIOAuth429IdentityForAccount(context.Background(), account)
}

func openAIOAuth429IdentityConcurrencyLimit(members []openAIOAuth429IdentityMember) int {
	limit := 0
	limited := false
	unlimited := false
	for _, member := range members {
		if member.Concurrency <= 0 {
			unlimited = true
			continue
		}
		limited = true
		if member.Concurrency > limit {
			limit = member.Concurrency
		}
	}
	if !limited && unlimited {
		return 0
	}
	return limit
}

func openAIOAuth429IdentitySlotID(identity string) int64 {
	sum := sha256.Sum256([]byte(openAIOAuth429IdentitySlotNamespace + identity))
	id := int64(binary.BigEndian.Uint64(sum[:8]) & 0x7fffffffffffffff)
	if id == 0 {
		id = 1
	}
	return -id
}

// AcquireOpenAIOAuthIdentitySlot reserves one upstream concurrency slot shared by duplicate local records.
func (s *OpenAIGatewayService) AcquireOpenAIOAuthIdentitySlot(ctx context.Context, account *Account) (func(), bool, error) {
	return s.acquireOpenAIOAuth429IdentitySlot(ctx, account)
}

func (s *OpenAIGatewayService) acquireOpenAIOAuth429IdentitySlot(ctx context.Context, account *Account) (func(), bool, error) {
	if s == nil || s.concurrencyService == nil || !s.openAIOAuth429RecoveryApplies(account) {
		return func() {}, true, nil
	}
	identity := s.openAIOAuth429IdentityForAccount(ctx, account)
	if identity == "" {
		return func() {}, true, nil
	}
	s.refreshOpenAIOAuth429IdentityIndex(ctx)
	s.openaiOAuth429IdentityMu.Lock()
	members := []openAIOAuth429IdentityMember(nil)
	if s.openaiOAuth429IdentityIndex != nil {
		members = append(members, s.openaiOAuth429IdentityIndex.byIdentity[identity]...)
	}
	s.openaiOAuth429IdentityMu.Unlock()
	if len(members) <= 1 {
		return func() {}, true, nil
	}
	limit := openAIOAuth429IdentityConcurrencyLimit(members)
	result, err := s.concurrencyService.AcquireAccountSlot(ctx, openAIOAuth429IdentitySlotID(identity), limit)
	if err != nil {
		return nil, false, err
	}
	if result == nil || !result.Acquired {
		return func() {}, false, nil
	}
	release := result.ReleaseFunc
	if release == nil {
		release = func() {}
	}
	return release, true, nil
}

func (s *OpenAIGatewayService) wrapAccountSlotWithIdentityAccount(ctx context.Context, accountID int64, account *Account, result *AcquireResult) (*AcquireResult, error) {
	if result == nil || !result.Acquired || s == nil {
		return result, nil
	}
	if account == nil {
		if s.accountRepo == nil {
			return result, nil
		}
		loaded, err := s.accountRepo.GetByID(ctx, accountID)
		if err != nil || loaded == nil {
			return result, nil
		}
		account = loaded
	}
	release, acquired, slotErr := s.acquireOpenAIOAuth429IdentitySlot(ctx, account)
	if slotErr != nil {
		if result.ReleaseFunc != nil {
			result.ReleaseFunc()
		}
		return nil, slotErr
	}
	if !acquired {
		if result.ReleaseFunc != nil {
			result.ReleaseFunc()
		}
		return &AcquireResult{Acquired: false}, nil
	}
	previous := result.ReleaseFunc
	result.ReleaseFunc = func() {
		release()
		if previous != nil {
			previous()
		}
	}
	return result, nil
}

// OpenAIOAuth429SiblingAccountIDs returns the other local records that share this account's upstream identity.
func (s *OpenAIGatewayService) OpenAIOAuth429SiblingAccountIDs(ctx context.Context, account *Account) []int64 {
	if !s.openAIOAuth429RecoveryApplies(account) {
		return nil
	}
	identity := s.openAIOAuth429IdentityForAccount(ctx, account)
	s.refreshOpenAIOAuth429IdentityIndex(ctx)
	s.openaiOAuth429IdentityMu.Lock()
	defer s.openaiOAuth429IdentityMu.Unlock()
	if s.openaiOAuth429IdentityIndex == nil {
		return nil
	}
	members := s.openaiOAuth429IdentityIndex.byIdentity[identity]
	ids := make([]int64, 0, len(members))
	for _, member := range members {
		if member.ID != account.ID {
			ids = append(ids, member.ID)
		}
	}
	return ids
}
