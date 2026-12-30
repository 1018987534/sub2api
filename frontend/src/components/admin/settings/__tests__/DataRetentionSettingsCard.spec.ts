import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import DataRetentionSettingsCard from '../DataRetentionSettingsCard.vue'
const mocks = vi.hoisted(() => ({ get:vi.fn(),put:vi.fn(),success:vi.fn(),error:vi.fn() }))
vi.mock('@/api/admin/dataRetention',()=>({ getDataRetention:mocks.get,updateDataRetention:mocks.put }))
vi.mock('@/stores',()=>({useAppStore:()=>({showSuccess:mocks.success,showError:mocks.error})}))
vi.mock('vue-i18n',()=>({useI18n:()=>({t:(key:string)=>key})}))
let wrapper:VueWrapper
async function open(days=30) { mocks.get.mockResolvedValue({retention_days:days});wrapper=mount(DataRetentionSettingsCard);await flushPromises() }
async function save() { await wrapper.findAll('button').at(-1)!.trigger('click');await flushPromises() }
beforeEach(()=>{vi.clearAllMocks();vi.spyOn(window,'confirm').mockReturnValue(true);mocks.put.mockImplementation(async v=>v)})
afterEach(()=>{wrapper?.unmount();vi.restoreAllMocks()})
describe('Data retention settings',()=>{
 it('loads the current persisted value and has 7/30 day presets',async()=>{
  await open();expect((wrapper.get('input').element as HTMLInputElement).value).toBe('30')
  await wrapper.findAll('button')[0]!.trigger('click');await save()
  expect(mocks.put).toHaveBeenLastCalledWith({retention_days:7});expect(window.confirm).toHaveBeenCalledOnce()
  await wrapper.findAll('button')[1]!.trigger('click');await save()
  expect(mocks.put).toHaveBeenLastCalledWith({retention_days:30});expect(mocks.success).toHaveBeenCalledTimes(2)
 })
 it('persists a custom integer',async()=>{await open(7);await wrapper.get('input').setValue('46');await save();expect(mocks.put).toHaveBeenCalledWith({retention_days:46})})
 it.each(['0','-1','1.5','3651',''])('does not save invalid days %s',async value=>{
  await open();await wrapper.get('input').setValue(value);await save();expect(mocks.put).not.toHaveBeenCalled();expect(mocks.error).toHaveBeenCalled()
 })
 it('does not save when a shorter window is cancelled',async()=>{
  await open();vi.mocked(window.confirm).mockReturnValue(false);await wrapper.get('input').setValue('7');await save();expect(mocks.put).not.toHaveBeenCalled()
 })
 it('keeps saving disabled after a load failure and supports retry',async()=>{
  mocks.get.mockRejectedValueOnce(new Error('offline'));wrapper=mount(DataRetentionSettingsCard);await flushPromises()
  expect(wrapper.get('fieldset').attributes('disabled')).toBeDefined();expect(wrapper.find('[role="alert"]').exists()).toBe(true)
  mocks.get.mockResolvedValue({retention_days:7});await wrapper.get('[role="alert"] button').trigger('click');await flushPromises()
  expect(wrapper.get('fieldset').attributes('disabled')).toBeUndefined();expect((wrapper.get('input').element as HTMLInputElement).value).toBe('7')
 })
 it('reports a storage failure and never reports success',async()=>{
  await open();mocks.put.mockRejectedValueOnce(new Error('offline'));await wrapper.get('input').setValue('7');await save();expect(mocks.error).toHaveBeenCalled();expect(mocks.success).not.toHaveBeenCalled()
 })
})
