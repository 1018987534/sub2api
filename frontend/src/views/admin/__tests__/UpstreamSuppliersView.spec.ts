import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'
const api = vi.hoisted(() => ({
 list: vi.fn(), accounts: vi.fn(), merge: vi.fn(), associate: vi.fn(), remove: vi.fn(), unlink: vi.fn(),
 get: vi.fn(), models: vi.fn(), delete: vi.fn(), schedule: vi.fn(), duplicate: vi.fn(), recover: vi.fn(), quota: vi.fn(), success: vi.fn(), error: vi.fn()
}))
vi.mock('@/api/client', () => ({ apiClient: {get:vi.fn(),post:vi.fn(),put:vi.fn(),delete:vi.fn()} }))
vi.mock('@/api/admin/upstreamSuppliers', async () => ({
 ...await vi.importActual<typeof import('@/api/admin/upstreamSuppliers')>('@/api/admin/upstreamSuppliers'),
 default: {list:api.list,accounts:api.accounts,merge:api.merge,associate:api.associate,remove:api.remove,unlink:api.unlink}
}))
vi.mock('@/api/admin', () => ({ adminAPI: {
 accounts:{getById:api.get,getAvailableModels:api.models,delete:api.delete,setSchedulable:api.schedule,duplicate:api.duplicate,recoverState:api.recover,resetAccountQuota:api.quota},
 groups:{getAll:vi.fn().mockResolvedValue([])},proxies:{getAll:vi.fn().mockResolvedValue([])}
} }))
vi.mock('@/stores', () => ({useAppStore:()=>({showSuccess:api.success,showError:api.error})}))
vi.mock('@/stores/app', () => ({useAppStore:()=>({showSuccess:api.success,showError:api.error,showInfo:vi.fn()})}))
vi.mock('vue-i18n', async () => ({...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),useI18n:()=>({t:(key:string)=>key})}))
import View from '../UpstreamSuppliersView.vue'
import Menu from '@/components/admin/account/AccountActionMenu.vue'
import TestModal from '@/components/admin/account/AccountTestModal.vue'
import StatsModal from '@/components/admin/account/AccountStatsModal.vue'
import SchedulePanel from '@/components/admin/account/ScheduledTestsPanel.vue'
import Pagination from '@/components/common/Pagination.vue'

const supplier = (id=1) => ({id,name:id===1?'HT':'黄桃',base_url:id===1?'https://ai.fixture.invalid':'https://zl.fixture.invalid',gateway_urls:[],recharge_url:'',balance:null,notes:'',account_count:3,created_at:'',updated_at:''})
const account = (id:number,platform='openai',name=`account ${id}`):Account => ({id,name,platform,type:'apikey',status:'active',schedulable:true,rate_multiplier:0.1,credentials:{base_url:'https://ai.fixture.invalid',model_mapping:{}},extra:{manual_supplier_id:'1'},groups:[],group_ids:[]} as unknown as Account)
let fixtures: Account[]
function mountView(){return mount(View,{global:{stubs:{
 AppLayout:{template:'<div><slot/></div>'},BaseDialog:{props:['show','title'],template:'<section v-if="show" :data-dialog="title"><slot/><slot name="footer"/></section>'},
 Icon:true,GroupBadge:true,PlatformIcon:true,StatusBadge:{props:['status'],template:'<span>{{ status }}</span>'},Pagination:true,
 SupplierFormDialog:true,SupplierKeyDialog:true,EditAccountModal:true,AccountModelSyncControls:true,AccountTestModal:true,AccountStatsModal:true,ScheduledTestsPanel:true,AccountActionMenu:true
}}})}
function rows(wrapper:ReturnType<typeof mountView>){return wrapper.findAll('[data-account-id]')}
function button(wrapper:ReturnType<typeof mountView>,text:string){const result=wrapper.findAll('button').find(b=>b.text()===text);if(!result)throw new Error('Missing button '+text);return result}
beforeEach(()=>{
 vi.clearAllMocks();fixtures=[account(1,'openai','image key'),account(2,'deepseek','DeepSeek key'),account(3,'gemini','Gemini key')]
 api.list.mockResolvedValue([supplier(),supplier(2)])
 api.accounts.mockImplementation(async()=>fixtures)
 api.get.mockImplementation(async(id:number)=>fixtures.find(a=>a.id===id))
 api.models.mockResolvedValue([{id:'deepseek-test',display_name:'DeepSeek test'}])
 api.schedule.mockImplementation(async(id:number,enabled:boolean)=>({...fixtures.find(a=>a.id===id),schedulable:enabled}))
 api.merge.mockResolvedValue({id:2,moved_accounts:3})
 api.delete.mockResolvedValue(undefined);api.duplicate.mockResolvedValue({...account(9),extra:{manual_supplier_id:'1'}})
 api.recover.mockResolvedValue(account(1));api.quota.mockResolvedValue(account(1))
})
describe('supplier account tools',()=>{
 it('combines model filtering with account search and resets pagination',async()=>{
  fixtures=Array.from({length:24},(_,i)=>account(i+1,i===23?'deepseek':'openai'))
  const view=mountView();await flushPromises()
  expect(rows(view)).toHaveLength(20)
  view.findComponent(Pagination).vm.$emit('update:page',2);await flushPromises();expect(rows(view)).toHaveLength(4)
  await view.get('select[aria-label="upstreamSuppliers.filterModelType"]').setValue('deepseek');await flushPromises()
  expect(rows(view)).toHaveLength(1);expect(rows(view)[0].attributes('data-account-id')).toBe('24')
  await view.get('input[aria-label="upstreamSuppliers.searchKeys"]').setValue('missing');expect(rows(view)).toHaveLength(0)
  await view.get('input[aria-label="upstreamSuppliers.searchKeys"]').setValue('account 24');expect(rows(view)).toHaveLength(1)
  view.unmount()
 })
 it('opens real account detail test and schedule dialogs',async()=>{
  const view=mountView();await flushPromises()
  await button(view,'upstreamSuppliers.test').trigger('click');await flushPromises()
  expect(api.get).toHaveBeenCalledWith(1);expect(view.findComponent(TestModal).props('account')?.id).toBe(1)
  await button(view,'admin.scheduledTests.schedule').trigger('click');await flushPromises()
  expect(api.models).toHaveBeenCalledWith(1);expect(view.findComponent(SchedulePanel).props('accountId')).toBe(1)
  expect(view.findComponent(SchedulePanel).props('modelOptions')).toEqual([{value:'deepseek-test',label:'DeepSeek test'}])
  view.unmount()
 })
 it('connects the account action menu to statistics recovery quota and duplication',async()=>{
  const view=mountView();await flushPromises();const menu=view.findComponent(Menu)
  menu.vm.$emit('stats',fixtures[0]);await flushPromises();expect(view.findComponent(StatsModal).props('account')?.id).toBe(1)
  menu.vm.$emit('recover-state',fixtures[0]);await flushPromises();expect(api.recover).toHaveBeenCalledWith(1)
  menu.vm.$emit('reset-quota',fixtures[0]);await flushPromises();expect(api.quota).toHaveBeenCalledWith(1)
  menu.vm.$emit('duplicate',fixtures[0]);await flushPromises();expect(api.duplicate).toHaveBeenCalledWith(1);expect(api.associate).not.toHaveBeenCalled()
  view.unmount()
 })
 it('requires confirmation before deleting and preserves the scheduling switch',async()=>{
  const view=mountView();await flushPromises()
  await view.get('tbody button[role="switch"]').trigger('click');await flushPromises();expect(api.schedule).toHaveBeenCalledWith(1,false)
  await button(view,'common.delete').trigger('click');expect(api.delete).not.toHaveBeenCalled()
  await view.get('[data-dialog="upstreamSuppliers.deleteKey"] button:last-child').trigger('click');await flushPromises();expect(api.delete).toHaveBeenCalledWith(1)
  view.unmount()
 })
 it('merges into the chosen supplier then reads back that supplier',async()=>{
  const view=mountView();await flushPromises()
  await button(view,'upstreamSuppliers.mergeSupplier').trigger('click')
  await view.get('#supplier-merge-target').setValue('2')
  await button(view,'upstreamSuppliers.confirmMerge').trigger('click');await flushPromises()
  expect(api.merge).toHaveBeenCalledWith(1,2);expect(api.accounts).toHaveBeenCalledWith(2)
  view.unmount()
 })
 it('ignores late schedule models after switching suppliers',async()=>{
  let finish!:(models:unknown[])=>void;api.models.mockReturnValueOnce(new Promise(resolve=>{finish=resolve}))
  const view=mountView();await flushPromises()
  await button(view,'admin.scheduledTests.schedule').trigger('click')
  const choices=view.findAll('aside button');await choices[1].trigger('click');await flushPromises()
  finish([{id:'stale'}]);await flushPromises();expect(view.findComponent(SchedulePanel).props('show')).toBe(false);expect(view.findComponent(SchedulePanel).props('modelOptions')).toEqual([])
  view.unmount()
 })
})
