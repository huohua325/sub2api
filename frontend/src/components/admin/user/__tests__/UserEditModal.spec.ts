import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import UserEditModal from '../UserEditModal.vue'

const { getLimit, setLimit } = vi.hoisted(() => ({ getLimit: vi.fn(), setLimit: vi.fn() }))
vi.mock('@/api/admin/users', () => ({ getExperimentConcurrency: getLimit, setExperimentConcurrency: setLimit }))

const { update, updateUserAttributeValues, showSuccess, showError } = vi.hoisted(() => ({
  update: vi.fn(),
  updateUserAttributeValues: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    users: { update },
    userAttributes: { updateUserAttributeValues }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess, showError })
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copyToClipboard: vi.fn() })
}))

// useStepUp pulls in the API client, which needs the real i18n instance.
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key
  })
}))

const mountModal = (concurrency: number) => mount(UserEditModal, {
  props: {
    show: true,
    user: { id: 7, email: 'user@example.test', username: 'user', notes: '', role: 'user', concurrency, rpm_limit: 0 } as never
  },
  global: {
    stubs: {
      BaseDialog: {
        props: ['show', 'title'],
        template: '<div v-if="show"><slot /><slot name="footer" /></div>'
      },
      Select: true,
      Icon: true,
      UserAttributeForm: true,
      TotpStepUpDialog: true
    }
  }
})

describe('UserEditModal concurrency', () => {
  beforeEach(() => {
    getLimit.mockReset().mockResolvedValue({ enabled: false, max_active: 1 })
    setLimit.mockReset()
    update.mockReset()
    updateUserAttributeValues.mockReset()
    showSuccess.mockReset()
    showError.mockReset()
    update.mockResolvedValue({})
  })

  // Regression coverage for issue #5977: the gateway treats concurrency <= 0 as
  // unlimited (AcquireUserSlot) and both the batch limits endpoint and the bulk
  // edit modal accept 0, so this dialog must not be the only place that rejects
  // it — doing so blocked every other edit on such a user.
  it('saves an unlimited (0) concurrency instead of blocking the whole form', async () => {
    const wrapper = mountModal(0)
    await wrapper.get('#user-rpm').setValue('30')

    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(showError).not.toHaveBeenCalled()
    expect(update).toHaveBeenCalledWith(7, expect.objectContaining({ concurrency: 0 }))
    expect(setLimit).not.toHaveBeenCalled()
    expect(wrapper.emitted('success')).toBeTruthy()
  })

  it('only writes an experiment change on submit, without updating the user profile', async () => {
    const wrapper = mountModal(100)
    await flushPromises()
    await wrapper.get('[role="switch"]').trigger('click')
    await wrapper.get('#experiment-limit').setValue('37')
    expect(setLimit).not.toHaveBeenCalled()
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(setLimit).toHaveBeenCalledWith(7, { enabled: true, max_active: 37 })
    expect(update).not.toHaveBeenCalled()
    expect(wrapper.emitted('success')).toBeTruthy()
  })

  it('validates both limits first and retries only failed writes', async () => {
    getLimit.mockResolvedValueOnce({ enabled: true, max_active: 10 })
    const wrapper = mountModal(100)
    await flushPromises()
    await wrapper.get('#user-concurrency').setValue('80')
    await wrapper.get('#experiment-limit').setValue('1001')
    await wrapper.get('form').trigger('submit')
    expect(update).not.toHaveBeenCalled()
    expect(setLimit).not.toHaveBeenCalled()
    await wrapper.get('#experiment-limit').setValue('25')
    setLimit.mockRejectedValueOnce(new Error('failed'))
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.emitted('close')).toBeFalsy()
    expect(showError).toHaveBeenCalledWith('admin.users.form.experimentConcurrencyPartial')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(update).toHaveBeenCalledTimes(1)
    expect(setLimit).toHaveBeenCalledTimes(2)
    expect(setLimit).toHaveBeenLastCalledWith(7, { enabled: true, max_active: 25 })
    expect(wrapper.emitted('close')).toBeTruthy()
  })

  it('does not block other edits or overwrite an unreadable limit', async () => {
    getLimit.mockRejectedValueOnce(new Error('unavailable'))
    const wrapper = mountModal(10)
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    await wrapper.get('#user-concurrency').setValue('0')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(update).toHaveBeenCalledWith(7, expect.objectContaining({ concurrency: 0 }))
    expect(setLimit).not.toHaveBeenCalled()
  })

  it('still rejects a negative concurrency', async () => {
    const wrapper = mountModal(3)

    await wrapper.get('[data-test="concurrency-input"]').setValue('-1')
    await wrapper.get('form').trigger('submit')
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('admin.users.concurrencyNonNegative')
    expect(update).not.toHaveBeenCalled()
  })
})
