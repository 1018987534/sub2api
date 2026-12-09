import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import GoodStudentRewardPanel from '../GoodStudentRewardPanel.vue'

const api = vi.hoisted(() => ({ list: vi.fn(), getById: vi.fn(), awardGoodStudents: vi.fn(), showError: vi.fn(), showSuccess: vi.fn() }))
vi.mock('@/api/admin/users', () => ({ list: api.list, getById: api.getById }))
vi.mock('@/api/lottery', () => ({ default: { awardGoodStudents: api.awardGoodStudents } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => api }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
const users = [{ id: 2, email: 'student2@example.test', username: '同学二', status: 'active' }, { id: 3, email: 'student3@example.test', status: 'active' }]
const stubs = { Icon: true, ConfirmDialog: { props: ['show'], template: '<button v-if="show" data-testid="confirm-rewards" @click="$emit(&quot;confirm&quot;)">confirm</button>' } }
async function selectUsers(view: ReturnType<typeof mount>) {
  await view.get('input[type=search]').setValue('student')
  await view.get('form').trigger('submit')
  await flushPromises()
  for (const checkbox of view.findAll('input[type=checkbox]')) await checkbox.setValue(true)
  await view.get('input[type=number]').setValue('7.25')
}
function sendButton(view: ReturnType<typeof mount>) { return view.findAll('button').find(button => ['admin.lottery.sendReward', 'admin.lottery.rewardSending'].includes(button.text()))! }
describe('GoodStudentRewardPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    api.list.mockResolvedValue({ items: users })
    api.getById.mockResolvedValue(users[0])
    api.awardGoodStudents.mockResolvedValue({ request_id: 'test', awarded_count: 2, total_amount: 14.5, replayed: false })
    vi.stubGlobal('crypto', { randomUUID: vi.fn(() => '00000000-0000-4000-8000-000000000001') })
  })
  it('selects users, confirms the per-user amount, sends once and clears selection', async () => {
    const view = mount(GoodStudentRewardPanel, { global: { stubs } })
    await selectUsers(view)
    expect(api.list).toHaveBeenCalledWith(1, 20, { search: 'student', status: 'active' })
    await sendButton(view).trigger('click')
    expect(api.awardGoodStudents).not.toHaveBeenCalled()
    await view.get('[data-testid=confirm-rewards]').trigger('click')
    await flushPromises()
    expect(api.awardGoodStudents).toHaveBeenCalledWith({ request_id: '00000000-0000-4000-8000-000000000001', user_ids: [2, 3], amount: 7.25 })
    expect(view.get('[role=status]').text()).toBe('admin.lottery.rewardSent')
    expect(view.findAll('input[type=checkbox]').every(input => !(input.element as HTMLInputElement).checked)).toBe(true)
    expect(sendButton(view).attributes('disabled')).toBeDefined()
    view.unmount()
  })
  it('retries an uncertain response with the same idempotency key and blocks a second in-flight send', async () => {
    const view = mount(GoodStudentRewardPanel, { global: { stubs } })
    await selectUsers(view)
    api.awardGoodStudents.mockRejectedValueOnce(new Error('response lost'))
    await sendButton(view).trigger('click')
    await view.get('[data-testid=confirm-rewards]').trigger('click')
    await flushPromises()
    expect(api.showError).toHaveBeenCalled()
    const first = api.awardGoodStudents.mock.calls[0][0]
    let resolve!: (value: unknown) => void
    api.awardGoodStudents.mockImplementationOnce(() => new Promise(done => { resolve = done }))
    await sendButton(view).trigger('click')
    await view.get('[data-testid=confirm-rewards]').trigger('click')
    expect(sendButton(view).attributes('disabled')).toBeDefined()
    expect(api.awardGoodStudents.mock.calls[1][0]).toEqual(first)
    resolve({ request_id: first.request_id, awarded_count: 2, total_amount: 14.5, replayed: true })
    await flushPromises()
    expect(api.awardGoodStudents).toHaveBeenCalledTimes(2)
    view.unmount()
  })
  it('supports exact user IDs and rejects invalid amounts', async () => {
    const view = mount(GoodStudentRewardPanel, { global: { stubs } })
    await view.get('input[type=search]').setValue('2')
    await view.get('form').trigger('submit')
    await flushPromises()
    expect(api.getById).toHaveBeenCalledWith(2)
    await view.get('input[type=checkbox]').setValue(true)
    for (const amount of ['0', '-1', '0.001', '1000000.01', '']) {
      await view.get('input[type=number]').setValue(amount)
      expect(sendButton(view).attributes('disabled')).toBeDefined()
    }
    expect(api.awardGoodStudents).not.toHaveBeenCalled()
    view.unmount()
  })
})
