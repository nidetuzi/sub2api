package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	AccountFingerprintProbeConfigExtraKey = "openai_fingerprint_probe_config"
	AccountFingerprintProbeStateExtraKey  = "openai_fingerprint_probe_state"

	AccountFingerprintProbePolicyNormal         = "normal"
	AccountFingerprintProbePolicyDisable        = "disable"
	AccountFingerprintProbePolicyLowestPriority = "lowest_priority"

	AccountFingerprintProbeResultPassed       = "passed"
	AccountFingerprintProbeResultDegraded     = "degraded"
	AccountFingerprintProbeResultError        = "error"
	AccountFingerprintProbeResultUnclassified = "unclassified"

	fingerprintAstraModel = "gpt-6-astra"
	fingerprintSolModel   = "gpt-6.1-sol"
	fingerprintAstraSol   = "gpt-6-astra/6.1-sol"
)

var errFingerprintProbeAccount = infraerrors.BadRequest(
	"FINGERPRINT_PROBE_ACCOUNT_UNSUPPORTED", "Model fingerprint detection requires an OpenAI OAuth or API key account",
)

type AccountFingerprintProbeConfig struct {
	Enabled         bool   `json:"enabled"`
	Model           string `json:"model"`
	IntervalMinutes int    `json:"interval_minutes"`
	Policy          string `json:"policy"`
	// PenaltyMinutes is how long a degraded result keeps the disable or
	// lowest-priority action. 0 keeps that action until recovery or a later pass.
	PenaltyMinutes int `json:"penalty_minutes"`
}

func (c AccountFingerprintProbeConfig) ExtraValue() map[string]any {
	return map[string]any{
		"enabled":          c.Enabled,
		"model":            c.Model,
		"interval_minutes": c.IntervalMinutes,
		"policy":           c.Policy,
		"penalty_minutes":  c.PenaltyMinutes,
	}
}

type AccountFingerprintProbeClaim struct {
	AccountID int64
	Config    AccountFingerprintProbeConfig
	ClaimedAt time.Time
}

type AccountFingerprintProbeResult struct {
	RequestedModel string
	DetectedModel  string
	Status         string
	StartedAt      time.Time
	CreatedAt      time.Time
}

type AccountFingerprintProbeRepository interface {
	ClaimDueAccountFingerprintProbes(ctx context.Context, now, leaseUntil time.Time, limit int) ([]AccountFingerprintProbeClaim, error)
	SaveAccountFingerprintProbeResult(ctx context.Context, account *Account, claim *AccountFingerprintProbeClaim, result *AccountFingerprintProbeResult) error
	ClearAccountFingerprintProbeState(ctx context.Context, accountID int64) error
}

func supportsAccountFingerprintProbe(account *Account) bool {
	return account.IsOpenAI() && !account.IsSyntheticUITest() && (account.IsOAuth() || account.Type == AccountTypeAPIKey)
}

func normalizeAccountFingerprintProbeConfig(extra map[string]any) (*AccountFingerprintProbeConfig, error) {
	value, present := extra[AccountFingerprintProbeConfigExtraKey]
	if !present {
		return nil, nil
	}
	invalid := func(message string) error {
		return infraerrors.BadRequest("FINGERPRINT_PROBE_CONFIG_INVALID", message)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, invalid("Invalid fingerprint probe configuration")
	}
	var config AccountFingerprintProbeConfig
	if err := json.Unmarshal(encoded, &config); err != nil {
		return nil, invalid("Invalid fingerprint probe configuration")
	}
	config.Model = strings.TrimSpace(config.Model)
	if config.Enabled && config.Model == "" {
		return nil, invalid("An enabled fingerprint probe requires a model")
	}
	if isOpenAIImageModel(config.Model) {
		return nil, invalid("Model fingerprint detection requires a text model")
	}
	if config.IntervalMinutes < 1 || config.IntervalMinutes > 525600 {
		return nil, invalid("Fingerprint probe interval must be between 1 and 525600 minutes")
	}
	if config.PenaltyMinutes < 0 || config.PenaltyMinutes > 525600 {
		return nil, invalid("Fingerprint probe penalty must be between 0 and 525600 minutes")
	}
	switch config.Policy {
	case AccountFingerprintProbePolicyNormal, AccountFingerprintProbePolicyDisable, AccountFingerprintProbePolicyLowestPriority:
		return &config, nil
	default:
		return nil, invalid("Invalid fingerprint probe policy")
	}
}

// FingerprintProbePolicy returns the routing action for the latest ranked test.
func (a *Account) FingerprintProbePolicy() string {
	return a.fingerprintProbePolicyAt(time.Now())
}

func (a *Account) fingerprintProbePolicyAt(now time.Time) string {
	if !supportsAccountFingerprintProbe(a) || !a.IsActive() || !a.fingerprintProbePenaltyActive(now) {
		return AccountFingerprintProbePolicyNormal
	}
	config, _ := a.Extra[AccountFingerprintProbeConfigExtraKey].(map[string]any)
	if enabled, _ := config["enabled"].(bool); !enabled {
		return AccountFingerprintProbePolicyNormal
	}
	policy, _ := config["policy"].(string)
	switch policy {
	case AccountFingerprintProbePolicyDisable, AccountFingerprintProbePolicyLowestPriority:
		return policy
	default:
		return AccountFingerprintProbePolicyNormal
	}
}

// fingerprintProbePenaltyActive reports whether a degraded result still applies
// its routing action. A missing or zero penalty keeps the action until recovery.
func (a *Account) fingerprintProbePenaltyActive(now time.Time) bool {
	if !a.HasDegradedFingerprintProbe() {
		return false
	}
	minutes := fingerprintProbePenaltyMinutes(a.Extra)
	if minutes <= 0 {
		return true
	}
	testedAt, ok := fingerprintProbeTestedAt(a.Extra)
	if !ok {
		return true
	}
	return now.Before(testedAt.Add(time.Duration(minutes) * time.Minute))
}

func fingerprintProbePenaltyMinutes(extra map[string]any) int {
	config, _ := extra[AccountFingerprintProbeConfigExtraKey].(map[string]any)
	switch value := config["penalty_minutes"].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case json.Number:
		minutes, _ := value.Int64()
		return int(minutes)
	default:
		return 0
	}
}

func fingerprintProbeTestedAt(extra map[string]any) (time.Time, bool) {
	state, _ := extra[AccountFingerprintProbeStateExtraKey].(map[string]any)
	raw, _ := state["tested_at"].(string)
	testedAt, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false
	}
	return testedAt, true
}

func (a *Account) HasDegradedFingerprintProbe() bool {
	state, _ := a.Extra[AccountFingerprintProbeStateExtraKey].(map[string]any)
	degraded, _ := state["degraded"].(bool)
	return degraded
}

func accountFingerprintModelIdentity(model string) string {
	// These public aliases route to the same models as their canonical IDs.
	switch model {
	case "gpt-6", "gpt-5.6":
		model = normalizeKnownOpenAICodexModel(model)
	}
	// Either member of this group can be the top result for the same model.
	switch model {
	case fingerprintAstraModel, fingerprintSolModel, fingerprintAstraSol:
		return fingerprintAstraSol
	default:
		return model
	}
}

func (s *AccountTestService) fingerprintProbeRepository() (AccountFingerprintProbeRepository, error) {
	return fingerprintProbeRepository(s.accountRepo)
}

func fingerprintProbeRepository(accountRepo AccountRepository) (AccountFingerprintProbeRepository, error) {
	repo, ok := accountRepo.(AccountFingerprintProbeRepository)
	if !ok {
		return nil, errors.New("fingerprint probe repository is unavailable")
	}
	return repo, nil
}
