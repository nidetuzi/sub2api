//go:build unit

package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNormalizeAccountFingerprintProbeConfigPenaltyMinutes(t *testing.T) {
	config, err := normalizeAccountFingerprintProbeConfig(map[string]any{
		AccountFingerprintProbeConfigExtraKey: map[string]any{
			"enabled":          true,
			"model":            "gpt-6.2-sol",
			"interval_minutes": 180,
			"policy":           AccountFingerprintProbePolicyDisable,
			"penalty_minutes":  90,
		},
	})
	require.NoError(t, err)
	require.Equal(t, 90, config.PenaltyMinutes)
	require.Equal(t, 90, config.ExtraValue()["penalty_minutes"])

	_, err = normalizeAccountFingerprintProbeConfig(map[string]any{
		AccountFingerprintProbeConfigExtraKey: map[string]any{
			"enabled":          true,
			"model":            "gpt-6.2-sol",
			"interval_minutes": 180,
			"policy":           AccountFingerprintProbePolicyLowestPriority,
			"penalty_minutes":  -1,
		},
	})
	require.Error(t, err)
}

func TestFingerprintProbePolicyExpiresAfterPenaltyMinutes(t *testing.T) {
	testedAt := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	account := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			AccountFingerprintProbeConfigExtraKey: map[string]any{
				"enabled":         true,
				"policy":          AccountFingerprintProbePolicyDisable,
				"penalty_minutes": float64(30),
			},
			AccountFingerprintProbeStateExtraKey: map[string]any{
				"degraded":  true,
				"tested_at": testedAt.Format(time.RFC3339),
			},
		},
	}

	require.Equal(t, AccountFingerprintProbePolicyDisable, account.fingerprintProbePolicyAt(testedAt.Add(29*time.Minute)))
	require.Equal(t, AccountFingerprintProbePolicyNormal, account.fingerprintProbePolicyAt(testedAt.Add(30*time.Minute)))

	account.Extra[AccountFingerprintProbeConfigExtraKey] = map[string]any{
		"enabled":         true,
		"policy":          AccountFingerprintProbePolicyLowestPriority,
		"penalty_minutes": 0,
	}
	require.Equal(t, AccountFingerprintProbePolicyLowestPriority, account.fingerprintProbePolicyAt(testedAt.Add(24*time.Hour)))

	account.Extra[AccountFingerprintProbeConfigExtraKey] = map[string]any{
		"enabled":         true,
		"policy":          AccountFingerprintProbePolicyDisable,
		"penalty_minutes": 30,
	}
	delete(account.Extra[AccountFingerprintProbeStateExtraKey].(map[string]any), "tested_at")
	require.Equal(t, AccountFingerprintProbePolicyDisable, account.fingerprintProbePolicyAt(testedAt.Add(24*time.Hour)))
}
