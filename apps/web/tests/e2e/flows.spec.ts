import { expect, test } from '@playwright/test'
import { toInstant } from '../../src/dates'
import { seedResource } from './fixtures'

test('crea, consulta, cancela y filtra una reserva persistida', async ({
  page,
  request,
}) => {
  const { resource, date, timeZone } = await seedResource(request, 'Sala E2E')

  await page.goto('/#/reservas/nueva')
  const dateInput = page.getByLabel('Fecha')
  await dateInput.fill(date)
  await expect(dateInput).toHaveValue(date)

  const from = toInstant(date, '00:00', timeZone)
  const [availability] = await Promise.all([
    page.waitForResponse(
      (response) => {
        const url = new URL(response.url())
        return (
          response.request().method() === 'GET' &&
          url.pathname === '/api/v1/recursos/' + resource.id + '/disponibilidades' &&
          url.searchParams.get('from') === from
        )
      },
      { timeout: 10_000 },
    ),
    page.getByLabel('Recurso').selectOption(resource.id),
  ])
  expect(availability.status(), 'HTTP de disponibilidad para ' + date).toBe(200)
  const { availableSlots } = (await availability.json()) as { availableSlots: unknown[] }
  expect(availableSlots.length, 'Horarios disponibles para ' + date).toBeGreaterThan(0)

  const slots = page.locator('section').filter({
    has: page.getByRole('heading', { name: 'Horarios disponibles', exact: true }),
  })
  const slotButtons = slots.getByRole('button', { pressed: false })
  await expect(slotButtons).toHaveCount(availableSlots.length)
  await slotButtons.first().click()
  await expect(slots.getByRole('button', { pressed: true })).toBeVisible()
  await page.getByRole('button', { name: 'Confirmar reserva' }).click()
  await expect(page.getByText('Reserva confirmada')).toBeVisible()

  await page.getByRole('button', { name: 'Ver reserva' }).click()
  await page.getByRole('button', { name: 'Cancelar reserva' }).click()
  await page.getByRole('button', { name: 'Confirmar cancelación' }).click()
  await expect(page.getByText('Reserva cancelada')).toBeVisible()

  await page.goto('/#/reservas')
  await page.getByLabel('Recurso').selectOption(resource.id)
  const status = page.getByLabel('Estado')
  const reservation = page.getByRole('article').filter({
    has: page.getByText(resource.name, { exact: true }),
  })

  await status.selectOption('confirmed')
  await expect(page.getByText('No hay reservas que coincidan.')).toBeVisible()
  await expect(reservation).toHaveCount(0)

  await status.selectOption('cancelled')
  await expect(reservation).toBeVisible()
  await expect(reservation.getByText('Cancelada', { exact: true })).toBeVisible()
})

test('muestra el listado en pantalla móvil sin desborde horizontal', async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 })
  await page.goto('/#/reservas')
  await expect(page.getByRole('heading', { name: 'Mis reservas' })).toBeVisible()
  expect(
    await page.evaluate(() => document.documentElement.scrollWidth),
  ).toBeLessThanOrEqual(375)
})
