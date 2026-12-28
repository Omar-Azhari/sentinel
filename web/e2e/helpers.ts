import { expect, type APIRequestContext, type Page } from '@playwright/test'

export const WS = 'corella'

/** Signs in through the demo-account shortcut on the sign-in page. */
export async function signIn(page: Page, name: string) {
  await page.goto('/login')
  await page.getByRole('button', { name: new RegExp(`^Fill in ${name}`) }).click()
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`/w/${WS}`))
}

/** CSRF token for direct API calls made with the page's session cookie. */
export async function csrf(request: APIRequestContext): Promise<string> {
  const res = await request.get('/api/auth/session')
  expect(res.ok()).toBeTruthy()
  const body = await res.json()
  return body.csrf_token as string
}

export async function api<T>(request: APIRequestContext, path: string): Promise<T> {
  const res = await request.get(path)
  expect(res.ok(), `${path} -> ${res.status()}`).toBeTruthy()
  return (await res.json()) as T
}

export type Incident = {
  id: string
  number: number
  monitor_id: string | null
  monitor_name: string | null
  service_name: string | null
  status: 'open' | 'acknowledged' | 'resolved'
  resolution: string | null
}

export async function activeIncidents(request: APIRequestContext, service = 'Checkout API'): Promise<Incident[]> {
  const page = await api<{ items: Incident[] }>(request, `/api/w/${WS}/incidents?status=active&page_size=100`)
  return page.items.filter((i) => i.service_name === service)
}

/** Sets a demo target mode through the Settings → Demo controls screen. */
export async function setTargetMode(page: Page, service: string, mode: string) {
  await page.goto(`/w/${WS}/settings?tab=demo`)
  const select = page.getByLabel(`Mode for ${service}`)
  await expect(select).toBeEnabled()
  if ((await select.inputValue()) === mode) return
  await select.selectOption(mode)
  await expect(page.getByText(`/${service} is now ${mode}.`, { exact: false })).toBeVisible()
}
