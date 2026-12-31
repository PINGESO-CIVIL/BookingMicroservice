import createClient from 'openapi-fetch'
import { useEffect, useState, type FormEvent } from 'react'
import { AgendaDemo } from './agenda-demo'
import type { components, paths } from '../../api/usuarios-roles'

type Session = components['schemas']['UsuarioActual']

const identity = createClient<paths>({
  baseUrl: globalThis.location?.origin,
  credentials: 'same-origin',
  cache: 'no-store',
})

async function currentSession(signal?: AbortSignal): Promise<Session | null> {
  const { data, response } = await identity.GET('/api/sesiones/actual', { signal })
  if (response.status === 401) return null
  if (!data) throw new Error('No se pudo consultar la sesión.')
  return data
}

export function AgendaSession() {
  const [session, setSession] = useState<Session | null>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    const controller = new AbortController()
    currentSession(controller.signal)
      .then(setSession)
      .catch(() => {
        if (!controller.signal.aborted) {
          setSession(null)
          setError('No se pudo consultar la sesión. Puedes volver a intentarlo.')
        }
      })
    return () => controller.abort()
  }, [])

  useEffect(() => {
    if (!session) return
    const timeout = window.setTimeout(
      () => setSession(null),
      Date.parse(session.expira_en) - Date.now(),
    )
    return () => window.clearTimeout(timeout)
  }, [session])

  async function login(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    setBusy(true)
    setError('')
    try {
      const { response } = await identity.POST('/api/sesiones', {
        body: {
          correo: String(form.get('correo') ?? '').trim(),
          contrasena: String(form.get('contrasena') ?? ''),
        },
      })
      if (response.status === 401) throw new Error('Correo o contraseña incorrectos.')
      if (response.status === 403)
        throw new Error('La cuenta no está activa o el origen no está autorizado.')
      if (response.status === 429)
        throw new Error('Demasiados intentos. Espera antes de volver a ingresar.')
      if (!response.ok) throw new Error('No se pudo iniciar sesión.')
      const authenticated = await currentSession()
      if (!authenticated)
        throw new Error('El navegador no pudo establecer la cookie de sesión.')
      setSession(authenticated)
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'No se pudo iniciar sesión.')
    } finally {
      setBusy(false)
    }
  }

  async function logout() {
    setError('')
    try {
      const { response } = await identity.DELETE('/api/sesiones/actual')
      if (!response.ok && response.status !== 401) throw new Error()
      setSession(null)
    } catch {
      setError('No se pudo cerrar la sesión. Vuelve a intentarlo.')
    }
  }

  if (session === undefined)
    return (
      <main className="agenda-login" aria-busy="true">
        Verificando sesión…
      </main>
    )
  if (session)
    return (
      <>
        {error && (
          <p className="agenda-session-error" role="alert">
            {error}
          </p>
        )}
        <AgendaDemo
          session={{ correo: session.correo, permisos: session.permisos ?? [] }}
          onLogout={() => void logout()}
        />
      </>
    )
  return (
    <main className="agenda-login">
      <form onSubmit={(event) => void login(event)}>
        <h1>Iniciar sesión en Agenda</h1>
        <label>
          Correo{' '}
          <input
            type="email"
            name="correo"
            autoComplete="username"
            maxLength={254}
            required
          />
        </label>
        <label>
          Contraseña{' '}
          <input
            type="password"
            name="contrasena"
            autoComplete="current-password"
            maxLength={72}
            required
          />
        </label>
        {error && (
          <p className="agenda-session-error" role="alert">
            {error}
          </p>
        )}
        <button className="agenda-session-button" type="submit" disabled={busy}>
          {busy ? 'Ingresando…' : 'Ingresar'}
        </button>
      </form>
    </main>
  )
}
