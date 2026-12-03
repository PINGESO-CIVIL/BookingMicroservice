import { expect, test } from '@playwright/test'
import { seedResource } from './fixtures'

test('crea, consulta, cancela y filtra una reserva persistida', async ({
  page,
  request,
}) => {
  const { resource, date } = await seedResource(request, 'Sala E2E')

  await page.goto('/#/reservas/nueva')
  await page.getByLabel('Recurso').selectOption(resource.id)
  await page.getByLabel('Fecha').fill(date)
  await page.getByRole('button', { name: '10:00 - 11:00', exact: true }).click()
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
