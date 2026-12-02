import { expect, test, type APIRequestContext } from '@playwright/test'
import { randomUUID } from 'node:crypto'

async function seedResource(request: APIRequestContext, label: string) {
  const target = new Date(Date.now() + 4 * 86_400_000)
  const date = target.toISOString().slice(0, 10)
  const dayOfWeek = target.getUTCDay() || 7
  const res = await request.post('/api/v1/recursos', {
    headers: { Authorization: 'Bearer demo-admin' },
    data: {
      name: `${label} ${randomUUID().slice(0, 6)}`,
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
  expect(res.status()).toBe(201)
  const resource = (await res.json()) as { id: string; name: string }
  return { resource, date }
}

test('crea, consulta, cancela y filtra una reserva persistida', async ({
  page,
  request,
}) => {
  const { resource, date } = await seedResource(request, 'Sala E2E')

  await page.goto('/#/reservas/nueva')
  await page.getByLabel('Recurso').selectOption({ label: resource.name })
  await page.getByLabel('Fecha').fill(date)
  await page
    .getByRole('button', { name: /\d\d:\d\d .* \d\d:\d\d/ })
    .first()
    .click()
  await page.getByRole('button', { name: 'Confirmar reserva' }).click()
  await expect(page.getByText('Reserva confirmada')).toBeVisible()

  await page.getByRole('button', { name: 'Ver reserva' }).click()
  await page.getByRole('button', { name: 'Cancelar reserva' }).click()
  await page.getByRole('button', { name: 'Confirmar cancelación' }).click()
  await expect(page.getByText('Reserva cancelada')).toBeVisible()

  await page.goto('/#/reservas')
  await page.getByLabel('Estado').selectOption('cancelled')
  await expect(page.getByText(resource.name).first()).toBeVisible()
})

test('muestra el listado en pantalla móvil sin desborde horizontal', async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 })
  await page.goto('/#/reservas')
  await expect(page.getByRole('heading', { name: 'Mis reservas' })).toBeVisible()
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(375)
})
