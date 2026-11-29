export const COPY_SUCCESS_EVENT = 'netdock:copy-success'

export async function copyText(value: string): Promise<void> {
  await navigator.clipboard.writeText(value)
  window.dispatchEvent(new CustomEvent(COPY_SUCCESS_EVENT))
}
