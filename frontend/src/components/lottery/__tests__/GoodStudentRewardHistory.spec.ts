import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import GoodStudentRewardHistory from '../GoodStudentRewardHistory.vue'

const { getRewardRecords } = vi.hoisted(() => ({ getRewardRecords: vi.fn() }))
vi.mock('@/api/lottery', () => ({ default: { getRewardRecords } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
const records = [
  { request_id: 'reward-history-001', user_id: 3, username: '同学三', email: 'student3@example.test', amount: 7.25, status: 'pending', created_at: '2026-12-30T01:00:00Z', claimed_at: null, credited_at: null, created_by: 1, creator_email: 'admin@example.test' },
  { request_id: 'reward-history-001', user_id: 2, username: '', email: 'student2@example.test', amount: 7.25, status: 'claimed', created_at: '2026-12-30T01:00:00Z', claimed_at: '2026-12-30T02:00:00Z', credited_at: '2026-12-30T02:00:00Z', created_by: 1, creator_email: 'admin@example.test' },
  { request_id: 'reward-history-old', user_id: 4, username: '老同学', email: 'student4@example.test', amount: 2, status: 'credited', created_at: '2026-12-09T01:00:00Z', claimed_at: null, credited_at: '2026-12-09T01:00:01Z', created_by: 1, creator_email: 'admin@example.test' }
]
const stubs = { Icon: true, Pagination: true }
function response(items = records, page = 1, total = items.length) { return { items, page, total, page_size: 20, pages: Math.ceil(total / 20) } }
function button(view: ReturnType<typeof mount>, label: string) { return view.findAll('button').find(item => item.text() === label)! }

describe('GoodStudentRewardHistory', () => {
  beforeEach(() => {
    getRewardRecords.mockReset().mockResolvedValue(response())
  })

  it('displays recipients, amounts, sender and exact pending, claimed and legacy credit states', async () => {
    const view = mount(GoodStudentRewardHistory, { global: { stubs } })
    await flushPromises()
    expect(getRewardRecords).toHaveBeenCalledWith({ status: '', search: '', page: 1, page_size: 20 })
    const rows = view.findAll('tbody tr')
    expect(rows).toHaveLength(3)
    expect(rows[0].text()).toContain('同学三')
    expect(rows[0].text()).toContain('student3@example.test')
    expect(rows[0].text()).toContain('7.25 coins')
    expect(rows[0].text()).toContain('admin@example.test')
    expect(rows[0].text()).toContain('admin.lottery.rewardPending')
    expect(rows[0].findAll('td')[4].text()).toBe('—')
    expect(rows[1].text()).toContain('admin.lottery.rewardClaimed')
    expect(rows[1].findAll('td')[4].text()).toBe(new Date(records[1].claimed_at!).toLocaleString())
    expect(rows[2].text()).toContain('admin.lottery.rewardCredited')
    expect(rows[2].findAll('td')[4].text()).toBe(new Date(records[2].credited_at!).toLocaleString())
    expect(view.findAll('input[type=checkbox]')).toHaveLength(0)
    view.unmount()
  })

  it.each(['pending', 'claimed', 'credited'])('filters %s records and combines recipient search', async status => {
    const view = mount(GoodStudentRewardHistory, { global: { stubs } })
    await flushPromises()
    await view.get('input[type=search]').setValue(' Student Two ')
    await view.get('select').setValue(status)
    await flushPromises()
    expect(getRewardRecords).toHaveBeenLastCalledWith({ status, search: 'Student Two', page: 1, page_size: 20 })
    view.unmount()
  })

  it('keeps the applied search across pages and does not apply unfinished input on refresh', async () => {
    getRewardRecords.mockImplementation(async params => response(records, params.page, 23))
    const view = mount(GoodStudentRewardHistory, { global: { stubs } })
    await flushPromises()
    await view.get('input[type=search]').setValue('2')
    await view.get('form').trigger('submit')
    await flushPromises()
    await view.get('input[type=search]').setValue('unfinished')
    view.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    await flushPromises()
    expect(getRewardRecords).toHaveBeenLastCalledWith({ status: '', search: '2', page: 2, page_size: 20 })
    await button(view, 'common.refresh').trigger('click')
    await flushPromises()
    expect(getRewardRecords).toHaveBeenLastCalledWith({ status: '', search: '2', page: 2, page_size: 20 })
    await view.get('select').setValue('claimed')
    await flushPromises()
    expect(getRewardRecords).toHaveBeenLastCalledWith({ status: 'claimed', search: 'unfinished', page: 1, page_size: 20 })
    view.unmount()
  })

  it('retains the last successful records while refreshing, shows failure and allows retry', async () => {
    const view = mount(GoodStudentRewardHistory, { global: { stubs } })
    await flushPromises()
    let reject!: (reason: unknown) => void
    getRewardRecords.mockImplementationOnce(() => new Promise((_resolve, fail) => { reject = fail }))
    await button(view, 'common.refresh').trigger('click')
    expect(view.findAll('tbody tr')).toHaveLength(3)
    expect(view.get('[role=status]').text()).toBe('common.loading')
    reject({ message: 'request unavailable' })
    await flushPromises()
    expect(view.get('[role=alert]').text()).toBe('request unavailable')
    expect(view.findAll('tbody tr')).toHaveLength(3)
    expect(button(view, 'common.refresh').attributes('disabled')).toBeUndefined()
    await button(view, 'common.refresh').trigger('click')
    await flushPromises()
    expect(view.find('[role=alert]').exists()).toBe(false)
    view.unmount()
  })

  it('ignores a late success and failure after a newer filter has finished', async () => {
    let resolve!: (value: unknown) => void
    let reject!: (reason: unknown) => void
    getRewardRecords.mockImplementationOnce(() => new Promise(done => { resolve = done }))
    const view = mount(GoodStudentRewardHistory, { global: { stubs } })
    getRewardRecords.mockImplementationOnce(() => new Promise((_done, fail) => { reject = fail }))
    await view.get('select').setValue('pending')
    getRewardRecords.mockResolvedValueOnce(response([records[1]]))
    await view.get('select').setValue('claimed')
    await flushPromises()
    resolve(response([records[0]]))
    reject(new Error('outdated failure'))
    await flushPromises()
    expect(view.findAll('tbody tr')).toHaveLength(1)
    expect(view.get('tbody tr').text()).toContain('student2@example.test')
    expect(view.find('[role=alert]').exists()).toBe(false)
    view.unmount()
  })

  it('retries the requested first page after a filter change fails on a later page', async () => {
    getRewardRecords.mockImplementation(async params => response(records, params.page, 23))
    const view = mount(GoodStudentRewardHistory, { global: { stubs } })
    await flushPromises()
    view.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    await flushPromises()
    getRewardRecords.mockRejectedValueOnce(new Error('filter response lost'))
    await view.get('select').setValue('claimed')
    await flushPromises()
    expect(view.get('[role=alert]').text()).toBe('filter response lost')
    await button(view, 'common.refresh').trigger('click')
    await flushPromises()
    expect(getRewardRecords).toHaveBeenLastCalledWith({ status: 'claimed', search: '', page: 1, page_size: 20 })
    view.unmount()
  })

  it('refreshes the first page after a successful send while retaining applied filters', async () => {
    const view = mount(GoodStudentRewardHistory, { global: { stubs } })
    await flushPromises()
    await view.get('select').setValue('pending')
    await flushPromises()
    const calls = getRewardRecords.mock.calls.length
    await view.setProps({ refreshKey: 1 })
    await flushPromises()
    expect(getRewardRecords).toHaveBeenCalledTimes(calls + 1)
    expect(getRewardRecords).toHaveBeenLastCalledWith({ status: 'pending', search: '', page: 1, page_size: 20 })
    view.unmount()
  })

  it('shows an honest empty state and an initial error separately', async () => {
    getRewardRecords.mockResolvedValueOnce(response([]))
    const view = mount(GoodStudentRewardHistory, { global: { stubs } })
    await flushPromises()
    expect(view.text()).toContain('admin.lottery.rewardRecordsEmpty')
    getRewardRecords.mockRejectedValueOnce({})
    await button(view, 'common.refresh').trigger('click')
    await flushPromises()
    expect(view.get('[role=alert]').text()).toBe('admin.lottery.rewardRecordsFailed')
    expect(view.text()).not.toContain('admin.lottery.rewardRecordsEmpty')
    view.unmount()
  })
})
