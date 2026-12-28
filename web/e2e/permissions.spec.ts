import { expect, test } from '@playwright/test'
import { csrf, signIn, WS } from './helpers'

test('a viewer can read but every change is refused, in the UI and by the API', async ({ page }) => {
  await signIn(page, 'Priya Raman')

  // UI: write actions are disabled and say why.
  await page.goto(`/w/${WS}/monitors`)
  const create = page.getByRole('button', { name: 'Create monitor', exact: true }).first()
  await expect(create).toHaveAttribute('aria-disabled', 'true')
  await expect(create).toHaveAccessibleDescription(/read-only access/)

  await page.goto(`/w/${WS}/alerts`)
  await expect(page.getByRole('button', { name: 'New rule', exact: true }).first()).toHaveAccessibleDescription(
    /Only workspace owners/,
  )

  // API: the server enforces the same rules regardless of the UI.
  const token = await csrf(page.request)
  const headers = { 'X-CSRF-Token': token, 'Content-Type': 'application/json' }
  const createRes = await page.request.post(`/api/w/${WS}/monitors`, {
    headers,
    data: { name: 'Should not exist', target_url: 'https://example.com/health' },
  })
  expect(createRes.status()).toBe(403)
  expect((await createRes.json()).error.code).toBe('forbidden')

  const audit = await page.request.get(`/api/w/${WS}/audit-log`)
  expect(audit.status()).toBe(403)

  // Tenant boundary: another workspace is indistinguishable from a missing one.
  const other = await page.request.get('/api/w/bilby/monitors')
  expect(other.status()).toBe(404)
})

test('state-changing requests without the CSRF token are refused', async ({ page }) => {
  await signIn(page, 'Mei Tanaka')
  const res = await page.request.post(`/api/w/${WS}/monitors/validate-target`, {
    headers: { 'Content-Type': 'application/json' },
    data: { url: 'https://example.com' },
  })
  expect(res.status()).toBe(403)
})

test('the public status page needs no sign-in and hides internal detail', async ({ page }) => {
  // Each test gets a fresh browser context, so this page has no session.
  await page.goto('/status/corella')
  await expect(page.getByRole('heading', { level: 1 })).toBeVisible()
  const raw = await (await page.request.get('/api/public/status/corella')).text()
  for (const secret of ['target_url', '127.0.0.1', 'target:8090', 'error_detail', 'visibility', 'note']) {
    expect(raw, `public payload must not contain ${secret}`).not.toContain(secret)
  }
})
