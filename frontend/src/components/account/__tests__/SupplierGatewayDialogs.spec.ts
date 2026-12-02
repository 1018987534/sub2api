import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
const api=vi.hoisted(()=>({create:vi.fn(),save:vi.fn()}))
vi.mock('@/api/client',()=>({apiClient:{get:vi.fn(),post:vi.fn(),put:vi.fn(),delete:vi.fn()}}))
vi.mock('@/api/admin/upstreamSuppliers',async()=>({...await vi.importActual<typeof import('@/api/admin/upstreamSuppliers')>('@/api/admin/upstreamSuppliers'),default:{createAccount:api.create,save:api.save}}))
vi.mock('vue-i18n',async()=>({...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),useI18n:()=>({t:(key:string)=>key})}))
import KeyDialog from '../SupplierKeyDialog.vue'
import FormDialog from '../SupplierFormDialog.vue'
const supplier={id:11,name:'黄桃',base_url:'https://main.invalid',gateway_urls:['https://alternate.invalid'],recharge_url:'',balance:null,notes:'keep',account_count:7,created_at:'',updated_at:''}
const globals={stubs:{BaseDialog:{template:'<div><slot/><slot name="footer"/></div>'},GroupSelector:true,PlatformIcon:true}}
beforeEach(()=>{vi.clearAllMocks();api.create.mockResolvedValue({id:9});api.save.mockResolvedValue({id:11})})
describe('supplier gateway forms',()=>{
 it('sends the chosen gateway for a new key and clears the key afterwards',async()=>{
  const view=mount(KeyDialog,{props:{show:false,supplier,groups:[]},global:globals});await view.setProps({show:true})
  await view.get('button[aria-label="DeepSeek"]').trigger('click')
  await view.get('#supplier-key-value').setValue('test-key')
  await view.get('select').setValue('https://alternate.invalid')
  await view.get('form').trigger('submit');await flushPromises()
  expect(api.create).toHaveBeenCalledWith(11,expect.objectContaining({platform:'deepseek',credentials:{api_key:'test-key',base_url:'https://alternate.invalid'}}))
  expect((view.get('#supplier-key-value').element as HTMLInputElement).value).toBe('');expect(view.emitted('created')).toHaveLength(1)
  view.unmount()
 })
 it('retains existing additional gateways when editing other supplier fields',async()=>{
  const view=mount(FormDialog,{props:{show:false,supplier},global:globals});await view.setProps({show:true})
  expect((view.get('#supplier-gateways').element as HTMLTextAreaElement).value).toBe('https://alternate.invalid')
  await view.get('#supplier-name').setValue('黄桃更新')
  await view.get('form').trigger('submit');await flushPromises()
  expect(api.save).toHaveBeenCalledWith(expect.objectContaining({name:'黄桃更新',base_url:'https://main.invalid',gateway_urls:['https://alternate.invalid'],notes:'keep'}),11)
  view.unmount()
 })
})
