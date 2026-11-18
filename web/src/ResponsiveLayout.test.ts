// @vitest-environment node
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, test } from 'vitest'

const styles = readFileSync(fileURLToPath(new URL('./styles.css', import.meta.url)), 'utf8')

describe('responsive page layout', () => {
  test('does not cap the personal portal width on wide screens', () => {
    expect(styles).not.toMatch(/\.portal-page\s*\{[^}]*max-width\s*:/)
  })

  test('hides scrollbar chrome without disabling scrolling', () => {
    expect(styles).not.toContain('scrollbar-width:thin')
    expect(styles).not.toMatch(/html\s*\{[^}]*overflow\s*:\s*hidden/)
    expect(styles).toContain('scrollbar-width:none')
  })

  test('keeps inbound checkbox choices on one compact row', () => {
    expect(styles).toMatch(/\.inbound-picker>label\s*\{[^}]*flex-direction:row/)
    expect(styles).toMatch(/\.inbound-picker input\s*\{[^}]*flex:\s*0 0 auto/)
  })

  test('uses the shared table shell instead of a custom subscription grid', () => {
    expect(styles).not.toContain('.subscription-table>div{grid-template-columns')
  })
})
