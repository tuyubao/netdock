// @vitest-environment jsdom

import { describe, expect, test, vi } from 'vitest'
import { COPY_SUCCESS_EVENT, copyText } from './clipboard'

describe('copyText', () => {
  test('writes the value and emits visible-feedback event', async () => {
    const writeText = vi.fn(async () => undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    const feedback = vi.fn()
    window.addEventListener(COPY_SUCCESS_EVENT, feedback)
    await copyText('subscription-url')
    window.removeEventListener(COPY_SUCCESS_EVENT, feedback)
    expect(writeText).toHaveBeenCalledWith('subscription-url')
    expect(feedback).toHaveBeenCalledTimes(1)
  })
})
