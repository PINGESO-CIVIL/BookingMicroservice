import { expect, test } from '@playwright/test'
import { randomUUID } from 'node:crypto'

test('admin accede a reservas realizadas y administra horarios del recurso', async ({
  page,
  request,
}) => {
  const target = new Date(Date.now() + 4 * 86_400_000)
  const dayOfWeek = target.getUTCDay() || 7
  const name = `Cancha Admin ${randomUUID().slice(0, 6)}`
  const created = await request.post('/api/v1/recursos', {
    headers: { Authorization: 'Bearer demo-admin' },
    data: {
      name,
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
  expect(created.status()).toBe(201)

  await page.goto('/')
  await page.getByRole('button', { name: 'Admin.' }).click()
  await page.getByRole('link', { name: 'Reservas realizadas' }).click()
  await expect(page.getByRole('heading', { name: 'Reservas realizadas' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Nueva reserva' })).toHaveCount(0)

  await page.getByRole('link', { name: 'Recursos' }).click()
  await expect(page.getByText(name)).toBeVisible()
  await page.getByRole('button', { name: 'Administrar recurso' }).first().click()
  await page.getByRole('tab', { name: 'Horarios' }).click()
  await expect(page.getByText('Horario semanal')).toBeVisible()
  await page.getByRole('tab', { name: 'Bloqueos' }).click()
  await expect(page.getByRole('button', { name: 'Agregar bloqueo' })).toBeVisible()
})
