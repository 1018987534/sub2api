import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import UserMenuVisibilitySettings from '../UserMenuVisibilitySettings.vue'
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
describe('UserMenuVisibilitySettings', () => {
  it('edits known user menus and restores default visibility', async () => {
    const view = mount(UserMenuVisibilitySettings, { props: { modelValue: ['lottery'] } })
    expect(view.findAll('input')).toHaveLength(0)
    await view.get('button').trigger('click')
    expect(view.findAll('input')).toHaveLength(16)
    expect((view.get('input[data-menu-id=lottery]').element as HTMLInputElement).checked).toBe(false)
    await view.get('input[data-menu-id=feedback]').setValue(false)
    expect(view.emitted('update:modelValue')?.[0]).toEqual([['feedback', 'lottery']])
    await view.setProps({ modelValue: ['feedback', 'lottery'] })
    await view.get('input[data-menu-id=lottery]').setValue(true)
    expect(view.emitted('update:modelValue')?.[1]).toEqual([['feedback']])
    await view.findAll('button')[1].trigger('click')
    expect(view.emitted('update:modelValue')?.[2]).toEqual([[]])
    expect(view.text()).toContain('userMenu.saveHint')
  })
})
