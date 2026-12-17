// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, expect, it, vi } from 'vitest'
import { confirmed, reservations, resources, resourceDetail } from '../src/api/fixtures'
import { AgendaDemo } from '../src/features/agenda/agenda-demo'

const json = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })

function stubAgendaFetch() {
  vi.stubGlobal(
    'fetch',
    vi.fn((req: Request) => {
      const url = new URL(req.url)
      if (url.pathname.includes('/disponibilidades')) {
        return Promise.resolve(
          json({
            resourceId: resources[0]!.id,
            enabled: true,
            timeZone: 'America/Santiago',
            from: '2026-11-04T00:00:00Z',
            to: '2026-11-05T00:00:00Z',
            availableWindows: [],
            availableSlots: [],
            slotDurationSeconds: 3600,
          }),
        )
      }
      if (url.pathname.match(/\/recursos\/[^/]+$/)) {
        return Promise.resolve(json(resourceDetail(resources[0]!.id)))
      }
      if (url.pathname.endsWith('/recursos')) {
        return Promise.resolve(json({ items: resources, nextCursor: null }))
      }
      if (url.pathname.match(/\/reservas\/[^/]+$/)) {
        return Promise.resolve(json(confirmed))
      }
      return Promise.resolve(json({ items: reservations, nextCursor: null }))
    }),
  )
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('navega por las vistas de usuario y administración en AgendaDemo', async () => {
  stubAgendaFetch()
  render(
    <MemoryRouter initialEntries={['/reservas']}>
      <AgendaDemo />
    </MemoryRouter>,
  )

  expect(await screen.findByRole('heading', { name: 'Mis reservas' })).toBeTruthy()
  fireEvent.click((await screen.findAllByRole('button', { name: 'Ver detalle' }))[0]!)
  expect(await screen.findByRole('heading', { name: 'Detalle de reserva' })).toBeTruthy()

  const editButton = screen.queryByRole('button', { name: 'Modificar' })
  if (editButton) {
    fireEvent.click(editButton)
    expect(await screen.findByRole('heading', { name: 'Modificar reserva' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Volver' }))
  }

  fireEvent.click(screen.getByRole('link', { name: 'Mis reservas' }))
  fireEvent.click(await screen.findByRole('button', { name: 'Nueva reserva' }))
  expect(await screen.findByRole('heading', { name: 'Nueva reserva' })).toBeTruthy()

  fireEvent.click(screen.getByRole('button', { name: 'Admin.' }))
  expect(await screen.findByRole('heading', { name: 'Recursos' })).toBeTruthy()

  fireEvent.click(await screen.findByRole('button', { name: 'Nuevo recurso' }))
  expect(await screen.findByRole('heading', { name: 'Crear recurso' })).toBeTruthy()

  fireEvent.click(screen.getByRole('link', { name: 'Recursos' }))
  fireEvent.click(
    (await screen.findAllByRole('button', { name: /Administrar recurso/ }))[0]!,
  )
  expect(await screen.findByRole('heading', { name: 'Administrar recurso' })).toBeTruthy()

  fireEvent.click(screen.getByRole('link', { name: 'Reservas realizadas' }))
  expect(await screen.findByRole('heading', { name: 'Reservas realizadas' })).toBeTruthy()

  fireEvent.click(screen.getByRole('button', { name: 'Usuario' }))
  expect(await screen.findByRole('heading', { name: 'Mis reservas' })).toBeTruthy()
})

it('redirige rutas administrativas al rol usuario', async () => {
  stubAgendaFetch()
  render(
    <MemoryRouter initialEntries={['/recursos']}>
      <AgendaDemo />
    </MemoryRouter>,
  )
  expect(await screen.findByRole('heading', { name: 'Mis reservas' })).toBeTruthy()
})
