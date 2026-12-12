import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { parse } from 'vue/compiler-sfc'

interface TemplateNode {
  tag?: string
  loc: { source: string }
  children?: TemplateNode[]
}

// Persisted rates use four decimal places. Check the real templates rather than
// a duplicate list of step values, including their existing positive/zero bounds.
const scope: [string, string[]][] = [
  ['src/components/account/CreateAccountModal.vue', ['form.rate_multiplier']],
  ['src/components/account/EditAccountModal.vue', ['form.rate_multiplier']],
  ['src/components/account/BulkEditAccountModal.vue', ['rateMultiplier']],
  ['src/views/admin/GroupsView.vue', [
    'createForm.rate_multiplier', 'editForm.rate_multiplier',
    'createForm.peak_rate_multiplier', 'editForm.peak_rate_multiplier',
    'createForm.image_rate_multiplier', 'editForm.image_rate_multiplier',
    'createForm.video_rate_multiplier', 'editForm.video_rate_multiplier',
    'createForm.batch_image_discount_multiplier', 'editForm.batch_image_discount_multiplier',
    'createForm.batch_image_hold_multiplier', 'editForm.batch_image_hold_multiplier'
  ]],
  ['src/components/admin/group/GroupRateMultipliersModal.vue', [
    'newRate', "entry.rate_multiplier ?? ''", 'batchFactor'
  ]],
  ['src/components/admin/user/UserAllowedGroupsModal.vue', ["config.customRate ?? ''"]],
  ['src/views/admin/SettingsView.vue', ['form.openai_oauth_scheduling_rate_multiplier']]
]

function collectInputs(node: TemplateNode): HTMLInputElement[] {
  const inputs: HTMLInputElement[] = []
  if (node.tag === 'input') {
    const template = document.createElement('template')
    template.innerHTML = node.loc.source
    inputs.push(template.content.querySelector('input')!)
  }
  for (const child of node.children ?? []) inputs.push(...collectInputs(child))
  return inputs
}

const inputs = scope.flatMap(([file, bindings]) => {
  const source = readFileSync(fileURLToPath(new URL('../../' + file, import.meta.url)), 'utf8')
  const { descriptor, errors } = parse(source)
  if (errors.length || !descriptor.template?.ast) throw new Error('Invalid template: ' + file)
  const matched = collectInputs(descriptor.template.ast as TemplateNode).flatMap(input => {
    const binding = input.getAttribute('v-model.number') || input.getAttribute(':value') || ''
    return bindings.includes(binding) ? [{ file, binding, input }] : []
  })
  for (const binding of bindings) {
    if (!matched.some(entry => entry.binding === binding)) throw new Error('Missing input: ' + file + ' ' + binding)
  }
  return matched
})

describe('four-decimal multiplier inputs', () => {
  it('covers all 22 relevant controls without omitting existing image/video rates', () => {
    expect(inputs).toHaveLength(22)
  })

  describe.each(inputs)('$file — $binding', ({ input: source }) => {
    it('accepts four decimals and keeps the value in a native form submission', () => {
      const input = source.cloneNode() as HTMLInputElement
      input.disabled = false
      const form = document.createElement('form')
      form.append(input)
      let payload: { rate_multiplier: number } | undefined
      form.addEventListener('submit', event => {
        event.preventDefault()
        payload = JSON.parse(JSON.stringify({ rate_multiplier: input.valueAsNumber }))
      })
      for (const value of ['0.0039', '0.0001', '1.2345', '0.001', '1']) {
        payload = undefined
        input.value = value
        expect(input.step).toBe('0.0001')
        expect(input.checkValidity(), value).toBe(true)
        form.requestSubmit()
        expect(payload).toEqual({ rate_multiplier: Number(value) })
        expect(input.value).toBe(value)
      }
    })

    it('marks a fifth decimal as a step mismatch without changing the input text', () => {
      const input = source.cloneNode() as HTMLInputElement
      input.value = '0.00391'
      expect(input.validity.stepMismatch).toBe(true)
      expect(input.value).toBe('0.00391')
    })

    it('keeps negative values invalid and preserves the existing zero/free distinction', () => {
      const input = source.cloneNode() as HTMLInputElement
      input.value = '-0.0001'
      expect(input.checkValidity()).toBe(false)
      input.value = '0'
      expect(input.checkValidity()).toBe(input.min === '0')
    })
  })
})
