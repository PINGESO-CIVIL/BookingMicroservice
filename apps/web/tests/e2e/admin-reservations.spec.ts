import { expect, test } from '@playwright/test'
import { seedResource } from './fixtures'

test('admin accede a reservas realizadas y administra horarios del recurso', async ({
  page,
  request,
}) => {
  const { resource } = await seedResource(request, 'Cancha Admin')

  await page.goto('/')
  await page.getByRole('button', { name: 'Admin.' }).click()
  await page.getByRole('link', { name: 'Reservas realizadas' }).click()
  await expect(page.getByRole('heading', { name: 'Reservas realizadas' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Nueva reserva' })).toHaveCount(0)

  await page.getByRole('link', { name: 'Recursos' }).click()
  const resourceCard = page.getByRole('article').filter({
    has: page.getByRole('heading', { name: resource.name, exact: true }),
  })
  await resourceCard.getByRole('button', { name: 'Administrar recurso' }).click()
  await expect(page.getByLabel('Nombre', { exact: true })).toHaveValue(resource.name)
  await page.getByRole('tab', { name: 'Horarios' }).click()
  await expect(page.getByText('Horario semanal')).toBeVisible()
  await page.getByRole('tab', { name: 'Bloqueos' }).click()
  await expect(page.getByRole('button', { name: 'Agregar bloqueo' })).toBeVisible()
})
