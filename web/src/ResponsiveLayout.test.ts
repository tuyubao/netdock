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

  test('keeps subscription client selectors in one full-width navigation strip', () => {
    expect(styles).toMatch(/\.subscription-client-cards\{[^}]*display:flex[^}]*flex-wrap:nowrap/)
    expect(styles).toMatch(/\.subscription-client-cards\{[^}]*margin:-24px -32px 16px[^}]*padding:10px 32px/)
    expect(styles).toMatch(/\.subscription-client-cards\{[^}]*overflow-x:auto/)
    expect(styles).toMatch(/\.subscription-client-card\{[^}]*flex:0 0 150px[^}]*width:150px/)
    expect(styles).toMatch(/\.client-card-select\{[^}]*min-height:40px/)
  })

  test('uses a compact Cloudflare-style subscription form', () => {
    expect(styles).toMatch(/\.subscription-option-grid\{[^}]*max-width:1180px[^}]*gap:16px 20px/)
    expect(styles).toMatch(/\.subscription-option-grid label\{[^}]*font-size:13px[^}]*font-weight:600/)
    expect(styles).toMatch(/\.subscription-option-grid input,[^}]*min-height:38px[^}]*border-radius:8px/)
    expect(styles).toMatch(/\.subscription-group-row\{[^}]*border:1px solid #d9d9d9[^}]*border-radius:8px/)
  })

  test('opens the last modal table action menu upward and removes the portal title divider', () => {
    expect(styles).toContain('.modal .data-table tbody tr:last-child .row-action-menu{top:auto;bottom:42px}')
    expect(styles).toContain('.portal-section>.section-title{padding:0 0 14px;border-bottom:0}')
  })

  test('removes outer portal section frames and lays client cards out responsively', () => {
    expect(styles).toContain('.portal-page>.portal-section{border:0;padding:0;border-radius:0}')
    expect(styles).toContain('.client-grid{grid-template-columns:repeat(3,minmax(0,1fr))')
    expect(styles).toContain('.client-card{max-width:none;width:100%')
    expect(styles).toContain('@media(max-width:1100px){.client-grid{grid-template-columns:repeat(2,minmax(0,1fr))}}')
  })
})
