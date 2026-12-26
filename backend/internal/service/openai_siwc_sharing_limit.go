package service

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const openAISubscriptionSharingUsageLimitCode = "subscription_sharing_usage_limit_exceeded"

// IsOpenAISubscriptionSharingUsageLimitError reports the ChatGPT subscription-sharing
// quota code. Matching is exact and ignores the error type, because upstream may
// return this code as invalid_request_error with HTTP 400.
func IsOpenAISubscriptionSharingUsageLimitError(payload []byte) bool {
	if len(payload) == 0 || !gjson.ValidBytes(payload) {
		return false
	}
	for _, path := range []string{"error.code", "code", "response.error.code", "body.error.code"} {
		if strings.EqualFold(strings.TrimSpace(gjson.GetBytes(payload, path).String()), openAISubscriptionSharingUsageLimitCode) {
			return true
		}
	}
	return false
}

func isOpenAISIWCSubscriptionSharingUsageLimit(account *Account, payload []byte) bool {
	return account != nil && account.IsOpenAISIWC() && IsOpenAISubscriptionSharingUsageLimitError(payload)
}

func openAIStreamTerminalShouldFailover(account *Account, eventType string, payload []byte, message string) bool {
	if isOpenAISIWCSubscriptionSharingUsageLimit(account, payload) {
		return true
	}
	if strings.TrimSpace(eventType) == "error" {
		return openAIStreamErrorEventShouldFailover(payload, message)
	}
	return openAIStreamFailedEventShouldFailover(payload, message)
}

func openAIStreamDataStartsClientOutputForAccount(account *Account, data, eventType string) bool {
	if strings.TrimSpace(eventType) == "error" && isOpenAISIWCSubscriptionSharingUsageLimit(account, []byte(strings.TrimSpace(data))) {
		return false
	}
	return openAIStreamDataStartsClientOutput(data, eventType)
}

func parseOpenAISubscriptionSharingResetAt(headers http.Header, body []byte, now time.Time) *time.Time {
	if !IsOpenAISubscriptionSharingUsageLimitError(body) {
		return nil
	}
	for _, prefix := range []string{"error", "response.error", "body.error", ""} {
		if resetAt := subscriptionSharingResetFromObject(body, prefix, now); resetAt != nil {
			return resetAt
		}
	}
	if resetAt := parseRetryAfterResetTime(headers, now); resetAt != nil && resetAt.After(now) {
		return resetAt
	}
	return nil
}

func subscriptionSharingResetFromObject(body []byte, prefix string, now time.Time) *time.Time {
	path := func(field string) string {
		if prefix == "" {
			return field
		}
		return prefix + "." + field
	}
	if resetsAt := gjson.GetBytes(body, path("resets_at")); resetsAt.Exists() {
		if unix := resetsAt.Int(); unix > 0 {
			resetAt := time.Unix(unix, 0)
			if resetAt.After(now) {
				return &resetAt
			}
		}
	}
	if resetsIn := gjson.GetBytes(body, path("resets_in_seconds")); resetsIn.Exists() {
		if seconds := resetsIn.Int(); seconds > 0 {
			resetAt := now.Add(time.Duration(seconds) * time.Second)
			return &resetAt
		}
	}
	return nil
}

// coolOpenAISIWCSubscriptionSharingLimit parks the whole SIWC account. An upstream
// reset wins; otherwise the existing 429 fallback cooldown is used. A disabled
// fallback leaves the account schedulable, matching ordinary 429 handling.
func (s *OpenAIGatewayService) coolOpenAISIWCSubscriptionSharingLimit(ctx context.Context, account *Account, headers http.Header, body []byte) {
	if s == nil || account == nil || !isOpenAISIWCSubscriptionSharingUsageLimit(account, body) {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	resetAt := parseOpenAISubscriptionSharingResetAt(headers, body, now)
	explicitReset := resetAt != nil
	if resetAt == nil {
		cooldown := time.Duration(defaultRateLimit429CooldownSeconds) * time.Second
		if s.rateLimitService != nil {
			configured, enabled := s.rateLimitService.get429FallbackCooldown(ctx, account)
			if !enabled {
				return
			}
			if configured > 0 {
				cooldown = configured
			}
		}
		fallback := now.Add(cooldown)
		resetAt = &fallback
	}
	if s.rateLimitService != nil {
		s.rateLimitService.notifyAccountSchedulingBlocked(account, *resetAt, "siwc_subscription_sharing_usage_limit")
	} else {
		s.BlockAccountScheduling(account, *resetAt, "siwc_subscription_sharing_usage_limit")
	}
	repo := s.accountRepo
	if repo == nil && s.rateLimitService != nil {
		repo = s.rateLimitService.accountRepo
	}
	if repo == nil {
		return
	}
	var err error
	if explicitReset {
		err = repo.SetRateLimited(ctx, account.ID, *resetAt)
	} else if extender, ok := repo.(ollamaCloudUsageRateLimitExtender); ok {
		err = extender.SetRateLimitedIfLater(ctx, account.ID, *resetAt)
	} else {
		err = repo.SetRateLimited(ctx, account.ID, *resetAt)
	}
	if err != nil {
		slog.Warn("siwc_subscription_sharing_cooldown_failed", "account_id", account.ID, "error", err)
		return
	}
	account.RateLimitResetAt = resetAt
}
