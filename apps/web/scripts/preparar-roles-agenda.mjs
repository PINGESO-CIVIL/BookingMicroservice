// Datos de prueba de Usuarios y Roles 7ff3f26. Solo para el entorno local.
const identity = 'http://127.0.0.1:5161'
const origin = process.env.FRONTEND_URL || 'http://127.0.0.1:5190'
const password = process.env.IDENTIDAD_ADMIN_PASSWORD
if (!password)
  throw new Error(
    'Define IDENTIDAD_ADMIN_PASSWORD con la contraseña del administrador de prueba.',
  )

const login = await fetch(identity + '/api/sesiones', {
  method: 'POST',
  headers: { 'Content-Type': 'application/json', Origin: origin },
  body: JSON.stringify({ correo: 'admin@dev.local', contrasena: password }),
  signal: AbortSignal.timeout(5000),
})
if (login.status === 401) {
  throw new Error(
    'Usuarios y Roles rechazó las credenciales de admin@dev.local (HTTP 401). Verifica la contraseña y que la instancia local haya cargado las cuentas de prueba.',
  )
}
if (login.status === 429) {
  throw new Error(
    'Usuarios y Roles bloqueó temporalmente el login por intentos fallidos (HTTP 429). Espera 15 minutos antes de reintentar.',
  )
}
if (!login.ok)
  throw new Error(`Usuarios y Roles rechazó el inicio de sesión (HTTP ${login.status}).`)
const cookie = login.headers
  .getSetCookie()
  .find((value) => value.startsWith('sesion='))
  ?.split(';')[0]
if (!cookie) throw new Error('Usuarios y Roles no devolvió la cookie sesion.')

async function request(path, method = 'GET', body) {
  const response = await fetch(identity + path, {
    method,
    headers: {
      Cookie: cookie,
      Origin: origin,
      ...(body && { 'Content-Type': 'application/json' }),
    },
    body: body && JSON.stringify(body),
    signal: AbortSignal.timeout(5000),
  })
  if (!response.ok)
    throw new Error(`${method} ${path} respondió HTTP ${response.status}.`)
  return response.json()
}

const base = [
  'reservas:leer',
  'reservas:operar',
  'recursos:leer',
  'notificaciones:operar',
]
const profiles = [
  {
    nombre: 'agenda_usuario',
    permisos: base,
    usuario: 'cccccccc-cccc-4ccc-8ccc-cccccccccccc',
  },
  {
    nombre: 'agenda_admin',
    permisos: [...base, 'reservas:administrar', 'recursos:administrar'],
    usuario: 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa',
  },
]
const roles = (await request('/api/roles')).datos ?? []
for (const { nombre, permisos, usuario } of profiles) {
  const role = roles.find((item) => item.nombre === nombre)
  if (
    role &&
    (role.permisos?.length !== permisos.length ||
      !permisos.every((permiso) => role.permisos.includes(permiso)))
  ) {
    throw new Error(
      `El rol ${nombre} existe con otros permisos. Revisa su configuración antes de continuar.`,
    )
  }
  const { id } = role ?? (await request('/api/roles', 'POST', { nombre, permisos }))
  const path = `/api/usuarios/${usuario}/roles`
  const assigned = ((await request(path)).roles ?? []).map((item) => item.id)
  if (!assigned.includes(id)) await request(path, 'PUT', { roles: [...assigned, id] })
  console.log(`Rol ${nombre} asignado.`)
}
