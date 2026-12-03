import { expect, type APIRequestContext } from '@playwright/test'
import { randomUUID } from 'node:crypto'
import { localParts } from '../../src/dates'

export async function seedResource(request: APIRequestContext, label: string) {
  const timeZone = 'America/Santiago'
  const today = localParts(new Date().toISOString(), timeZone).date
  const target = new Date(today + 'T12:00:00Z')
  target.setUTCDate(target.getUTCDate() + 4)
  const date = target.toISOString().slice(0, 10)
  const dayOfWeek = target.getUTCDay() || 7
  const res = await request.post('/api/v1/recursos', {
    headers: { Authorization: 'Bearer demo-admin' },
    data: {
      name: `${label} ${randomUUID().slice(0, 6)}`,
      enabled: true,
      timeZone,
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
  await expect(res).toBeOK()
  expect(res.status()).toBe(201)
  const resource = (await res.json()) as { id: string; name: string }
  return { resource, date, timeZone }
}
