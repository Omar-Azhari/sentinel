import { expect, test } from '@playwright/test'
import { activeIncidents, api, setTargetMode, signIn, WS, type Incident } from './helpers'

// Main incident workflow, end to end against the real stack:
// healthy -> failing -> exactly one incident per monitor after the threshold
// -> notifications in the outbox -> acknowledge + private note -> public
// status update -> recovery -> automatic resolution -> the private note is
// absent from the public page and its API payload.

test.describe.configure({ mode: 'serial' })

test('an outage is detected, handled, communicated and auto-resolved', async ({ page }) => {
  const marker = `E2E-PRIVATE-${Date.now()}`
  const publicTitle = `E2E checkout errors ${Date.now()}`

  await signIn(page, 'Mei Tanaka')
  await setTargetMode(page, 'checkout-api', 'healthy')

  // Start from a clean slate for the Checkout service.
  await expect
    .poll(async () => (await activeIncidents(page.request)).length, {
      message: 'no Checkout incident should be open before the test',
      timeout: 90_000,
      intervals: [3_000],
    })
    .toBe(0)

  // 1. Break the service.
  await setTargetMode(page, 'checkout-api', 'failing')

  // 2. Incidents open after the failure threshold: one per affected monitor.
  let open: Incident[] = []
  await expect
    .poll(
      async () => {
        open = await activeIncidents(page.request)
        return open.length
      },
      { message: 'incidents should open after consecutive failures', timeout: 120_000, intervals: [3_000] },
    )
    .toBeGreaterThan(0)
  // Give every checkout monitor time to cross its threshold, then check that
  // no monitor has more than one open incident (no duplicates).
  await page.waitForTimeout(25_000)
  open = await activeIncidents(page.request)
  const perMonitor = new Map<string, number>()
  for (const i of open) perMonitor.set(i.monitor_id ?? '', (perMonitor.get(i.monitor_id ?? '') ?? 0) + 1)
  for (const [monitor, n] of perMonitor) expect(n, `open incidents for monitor ${monitor}`).toBe(1)

  const inc = open.find((i) => i.monitor_name === 'Checkout API health') ?? open[0]

  // 3. The opening notification is in the outbox exactly once per channel. On a
  // repeat run within the rule's cooldown it is recorded as suppressed instead
  // of sent, which is the intended flap protection.
  type Outbox = { items: { event_type: string; status: string; channel_id: string | null }[] }
  let opened: Outbox['items'] = []
  await expect
    .poll(
      async () => {
        const n = await api<Outbox>(page.request, `/api/w/${WS}/notifications?incident=${inc.id}`)
        opened = n.items.filter((x) => x.event_type === 'incident.opened')
        return opened.length > 0 && opened.every((x) => x.status === 'sent' || x.status === 'suppressed')
      },
      { timeout: 30_000, intervals: [2_000] },
    )
    .toBe(true)
  const perChannel = new Set(opened.map((x) => x.channel_id))
  expect(perChannel.size, 'one opened notification per channel').toBe(opened.length)

  // 4. The overview shows it live.
  await page.goto(`/w/${WS}`)
  await expect(page.getByRole('region', { name: /Active incidents/ })).toContainText(`INC-${inc.number}`)

  // 5. Acknowledge and add a private note.
  await page.goto(`/w/${WS}/incidents/${inc.id}`)
  await page.getByRole('button', { name: 'Acknowledge', exact: true }).click()
  await expect(page.getByText('Mei Tanaka acknowledged the incident and took ownership.')).toBeVisible()
  await page.getByLabel('Add a private note').fill(`${marker}: rolling back the payment gateway config.`)
  await page.getByRole('button', { name: 'Add note', exact: true }).click()
  await expect(page.getByText(`${marker}: rolling back the payment gateway config.`)).toBeVisible()
  await expect(page.getByText('Never shown publicly').first()).toBeVisible()

  // 6. Draft and publish a public status update linked to the incident.
  await page.getByRole('link', { name: 'Public update', exact: true }).click()
  await page.getByLabel('Public title').fill(publicTitle)
  await page.getByLabel('First update').fill('Some customers cannot complete payment. We are investigating.')
  await page.getByRole('button', { name: 'Save as draft' }).click()
  const card = page.getByRole('region', { name: publicTitle })
  await expect(card).toContainText('Not yet public')
  await card.getByRole('button', { name: 'Publish', exact: true }).click()
  await page.getByRole('dialog').getByRole('button', { name: 'Publish update' }).click()
  await expect(card.getByText('Public', { exact: true })).toBeVisible()

  // 7. Recover the service; the incident resolves itself after the recovery threshold.
  await setTargetMode(page, 'checkout-api', 'healthy')
  await expect
    .poll(
      async () => {
        const d = await api<{ incident: Incident }>(page.request, `/api/w/${WS}/incidents/${inc.id}`)
        return d.incident.status
      },
      { message: 'incident should resolve automatically', timeout: 120_000, intervals: [3_000] },
    )
    .toBe('resolved')
  await page.goto(`/w/${WS}/incidents/${inc.id}`)
  await expect(page.getByText('Resolved automatically', { exact: true })).toBeVisible()

  // 8. The public page shows the update but never the private note or internals.
  await page.goto('/status/corella')
  await expect(page.getByText(publicTitle)).toBeVisible()
  await expect(page.getByText('Some customers cannot complete payment. We are investigating.').first()).toBeVisible()
  const body = await page.locator('body').innerText()
  expect(body).not.toContain(marker)
  const raw = await (await page.request.get('/api/public/status/corella')).text()
  expect(raw).not.toContain(marker)
  expect(raw).not.toContain('checkout-api/health')
  expect(raw).not.toContain(inc.id)
})
