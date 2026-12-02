import { expect, test } from '@playwright/test'
import { randomUUID } from 'node:crypto'

test('la pantalla consume una respuesta HTTP real sin marcador mock', async ({
  page,
}) => {
  const responsePromise = page.waitForResponse(
    (r) => r.url().includes('/api/v1/reservas') && r.request().method() === 'GET',
  )
  await page.goto('/#/reservas')
  const response = await responsePromise
  expect(response.status()).toBe(200)
  expect(response.headers()['x-mock-response']).toBeUndefined()
  const payload = (await response.json()) as { items: unknown[] }
  expect(Array.isArray(payload.items)).toBe(true)
})

test('crear y cancelar usan HTTP real y persisten en PostgreSQL', async ({ request }) => {
  const target = new Date(Date.now() + 5 * 86_400_000)
  const dayISO = target.toISOString().slice(0, 10)
  const dayOfWeek = target.getUTCDay() || 7

  const resCreate = await request.post('/api/v1/recursos', {
    headers: { Authorization: 'Bearer demo-admin' },
    data: {
      name: `HTTP Persist ${randomUUID().slice(0, 6)}`,
      enabled: true,
      timeZone: 'America/Santiago',
      policy: {
        cancellationNoticeSeconds: 3600,
        minDurationSeconds: 3600,
        maxDurationSeconds: 7200,
        slotDurationSeconds: 3600,
      },
      weeklySchedule: [{ dayOfWeek, startLocalTime: '10:00', endLocalTime: '18:00' }],
      attributes: {},
    },
  })
  expect(resCreate.status()).toBe(201)
  const resource = (await resCreate.json()) as { id: string }

  const from = `${dayISO}T00:00:00Z`
  const to = new Date(Date.parse(from) + 2 * 86_400_000).toISOString()
  const availRes = await request.get(
    `/api/v1/recursos/${resource.id}/disponibilidades?from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`,
    { headers: { Authorization: 'Bearer demo-user' } },
  )
  expect(availRes.status()).toBe(200)
  const avail = (await availRes.json()) as {
    availableSlots: { startAt: string; endAt: string }[]
  }
  expect(avail.availableSlots.length).toBeGreaterThan(0)
  const slot = avail.availableSlots[0]

  const creation = await request.post('/api/v1/reservas', {
    headers: { Authorization: 'Bearer demo-user', 'Idempotency-Key': randomUUID() },
    data: {
      resourceId: resource.id,
      startAt: slot.startAt,
      endAt: slot.endAt,
      attributes: {},
    },
  })
  expect(creation.status()).toBe(201)
  const created = (await creation.json()) as { id: string; version: number }

  const detail = await request.get(`/api/v1/reservas/${created.id}`, {
    headers: { Authorization: 'Bearer demo-user' },
  })
  expect(detail.status()).toBe(200)

  const cancellation = await request.post(
    `/api/v1/reservas/${created.id}/cancelaciones`,
    {
      headers: { Authorization: 'Bearer demo-user' },
      data: { expectedVersion: created.version },
    },
  )
  expect(cancellation.status()).toBe(200)
  expect(((await cancellation.json()) as { status: string }).status).toBe('cancelled')

  const after = await request.get(`/api/v1/reservas/${created.id}`, {
    headers: { Authorization: 'Bearer demo-user' },
  })
  expect(((await after.json()) as { status: string }).status).toBe('cancelled')
})
