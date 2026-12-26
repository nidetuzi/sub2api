import { enableAutoUnmount, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@/api/admin/system', () => ({
  restartService: vi.fn(),
  performUpdate: vi.fn(),
  getRollbackVersions: vi.fn(),
  rollback: vi.fn()
}))
vi.mock('@/stores', () => ({
  useAuthStore: () => ({ isAdmin: true }),
  useAppStore: () => ({
    currentVersion: '0.2.32',
    latestVersion: '0.2.33',
    hasUpdate: true,
    buildType: 'release',
    updateMethod: 'docker',
    dockerImage: 'ghcr.io/nidetuzi/sub2api',
    githubRepo: 'nidetuzi/sub2api',
    fetchVersion: vi.fn(),
    clearVersionCache: vi.fn()
  })
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copied: false, copyToClipboard: vi.fn() })
}))

enableAutoUnmount(afterEach)

describe('VersionBadge docker updates', () => {
  it('shows GHCR pull commands instead of in-place update', async () => {
    const { default: VersionBadge } = await import('../VersionBadge.vue')
    const wrapper = mount(VersionBadge)
    await wrapper.get('button').trigger('click')

    expect(wrapper.text()).toContain('version.dockerUpdateHint')
    expect(wrapper.text()).toContain('docker pull ghcr.io/nidetuzi/sub2api:0.2.33')
    expect(wrapper.text()).toContain('image: ghcr.io/nidetuzi/sub2api:0.2.33')
    expect(wrapper.text()).not.toContain('version.updateNow')
  })
})
