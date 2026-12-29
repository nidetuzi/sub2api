import { describe, expect, it } from 'vitest'
import type { Account } from '@/types'
import {
  buildFingerprintProbeConfig,
  fingerprintProbePenaltyUntil,
  isAccountFingerprintPenaltyActive,
  readFingerprintProbeForm,
  validateFingerprintProbeConfig
} from '../openaiFingerprintProbe'

function degradedAccount(overrides: {
  penaltyMinutes?: number
  testedAt?: string
  policy?: 'normal' | 'disable' | 'lowest_priority'
} = {}): Account {
  return {
    id: 1,
    name: 'fp',
    platform: 'openai',
    type: 'apikey',
    status: 'active',
    schedulable: true,
    extra: {
      openai_fingerprint_probe_config: {
        enabled: true,
        model: 'gpt-6.2-sol',
        interval_minutes: 60,
        policy: overrides.policy ?? 'disable',
        penalty_minutes: overrides.penaltyMinutes
      },
      openai_fingerprint_probe_state: {
        degraded: true,
        requested_model: 'gpt-6.2-sol',
        detected_model: 'gpt-5',
        tested_at: overrides.testedAt ?? '2026-12-29T02:00:00Z'
      }
    }
  } as Account
}

describe('openai fingerprint penalty', () => {
  it('keeps a missing duration permanent and expires a positive duration', () => {
    const permanent = degradedAccount()
    expect(fingerprintProbePenaltyUntil(permanent)).toBeNull()
    expect(isAccountFingerprintPenaltyActive(permanent, Date.parse('2026-12-30T02:00:00Z'))).toBe(true)

    const timed = degradedAccount({ penaltyMinutes: 30 })
    const until = fingerprintProbePenaltyUntil(timed)
    expect(until?.toISOString()).toBe('2026-12-29T02:30:00.000Z')
    expect(isAccountFingerprintPenaltyActive(timed, Date.parse('2026-12-29T02:29:00Z'))).toBe(true)
    expect(isAccountFingerprintPenaltyActive(timed, Date.parse('2026-12-29T02:30:00Z'))).toBe(false)
  })

  it('round-trips and validates penalty minutes', () => {
    const form = readFingerprintProbeForm({
      enabled: true,
      model: 'gpt-6.2-sol',
      interval_minutes: 60,
      policy: 'lowest_priority',
      penalty_minutes: 45
    })
    expect(form.penaltyMinutes).toBe('45')
    expect(buildFingerprintProbeConfig(form).penalty_minutes).toBe(45)
    expect(validateFingerprintProbeConfig({
      enabled: true,
      model: 'gpt-6.2-sol',
      interval_minutes: 60,
      policy: 'disable',
      penalty_minutes: -1
    })).toBe('admin.accounts.fingerprintProbe.penaltyInvalid')
  })
})
