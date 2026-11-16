// @vitest-environment node
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, test } from 'vitest'

const sourceDir = fileURLToPath(new URL('.', import.meta.url))
const pageSources = ['App.tsx', 'PhasePages.tsx', 'SubscriptionConfigPage.tsx']
  .map((file) => readFileSync(`${sourceDir}${file}`, 'utf8'))
  .join('\n')

describe('page copy', () => {
  test('does not render small-print or technical helper copy on pages and dialogs', () => {
    expect(pageSources).not.toContain('<small')
    expect(pageSources).not.toContain('className="form-help"')
    expect(pageSources).not.toContain('SUSPEND 复用现有用户服务')
    expect(pageSources).not.toContain('SUSPEND delegates to the existing user service')
  })
})
