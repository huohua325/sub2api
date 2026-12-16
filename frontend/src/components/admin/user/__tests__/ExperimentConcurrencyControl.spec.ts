import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ExperimentConcurrencyControl from '../ExperimentConcurrencyControl.vue'

const mocks = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@/api/admin/users', () => ({ getExperimentConcurrency: mocks.get }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

beforeEach(() => {
  vi.clearAllMocks()
  mocks.get.mockResolvedValue({ enabled: false, max_active: 1 })
})

describe('per-user experiment concurrency', () => {
  it('discards an unused draft without granting access', async () => {
    const wrapper = mount(ExperimentConcurrencyControl, { props: { userId: 7 } })
    await flushPromises()
    expect(wrapper.vm.change).toBeUndefined()
    expect(wrapper.find('input').exists()).toBe(false)
    await wrapper.get('[role="switch"]').trigger('click')
    await wrapper.get('input').setValue('37')
    expect(wrapper.vm.change).toEqual({ enabled: true, max_active: 37 })
    await wrapper.get('[role="switch"]').trigger('click')
    expect(wrapper.vm.change).toBeUndefined()
    wrapper.unmount()
  })

  it('revokes with the saved limit even when the input was cleared', async () => {
    mocks.get.mockResolvedValueOnce({ enabled: true, max_active: 12 })
    const wrapper = mount(ExperimentConcurrencyControl, { props: { userId: 7 } })
    await flushPromises()
    await wrapper.get('input').setValue('')
    await wrapper.get('[role="switch"]').trigger('click')
    expect(wrapper.vm.change).toEqual({ enabled: false, max_active: 12 })
    wrapper.unmount()
  })

  it('does not overwrite a new user with a late response from the previous user', async () => {
    let resolveFirst: (value: { enabled: boolean; max_active: number }) => void = () => {}
    mocks.get.mockImplementationOnce(() => new Promise(resolve => { resolveFirst = resolve }))
    const wrapper = mount(ExperimentConcurrencyControl, { props: { userId: 7 } })
    mocks.get.mockResolvedValueOnce({ enabled: true, max_active: 12 })
    await wrapper.setProps({ userId: 8 })
    await flushPromises()
    resolveFirst({ enabled: true, max_active: 90 })
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('[data-testid="experiment-concurrency-input"]').element.value).toBe('12')
    expect(wrapper.vm.change).toBeUndefined()
    wrapper.unmount()
  })
})
