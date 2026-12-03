import { readFileSync, writeFileSync, mkdirSync } from 'node:fs'
import { strict as assert } from 'node:assert'
import { randomUUID } from 'node:crypto'
import { parse } from 'yaml'
import Ajv2020 from 'ajv/dist/2020.js'
import addFormats from 'ajv-formats'

const spec = parse(readFileSync(new URL('../../../contracts/openapi.yaml', import.meta.url), 'utf8'))
const base = (process.env.MOCK_BASE_URL ?? process.env.BOOKING_API_URL ?? 'http://127.0.0.1:5191').replace(/\/$/, '')
const ajv = new Ajv2020({ strict: false, allErrors: true, validateFormats: true })
addFormats(ajv)
ajv.addFormat('int64', { type: 'number', validate: Number.isInteger })

const resolve = value => value.$ref ? resolve(value.$ref.slice(2).split('/').reduce((current, key) => current[key], spec)) : value
const validateSchema = schema => {
  const document = JSON.parse(JSON.stringify({ ...schema, $defs: spec.components.schemas }).replaceAll('#/components/schemas/', '#/$defs/'))
  return ajv.compile(document)
}

const documented = Object.entries(spec.paths).flatMap(([path, operations]) =>
  Object.entries(operations)
    .filter(([method]) => ['get', 'post', 'patch', 'put', 'delete', 'head', 'options', 'trace'].includes(method))
    .map(([method, operation]) => {
      assert.ok(operation['x-permission'], `Falta el permiso para ${method} ${path}`)
      return `${method} ${path}`
    }),
)

const covered = new Set()
const checks = []

async function callContract(method, template, path, { role = 'demo-admin', body, expected, idempotencyKey } = {}) {
  const operation = spec.paths[template][method]
  assert.ok(operation, `Operación no documentada: ${method} ${template}`)
  const requestSchema = operation.requestBody?.content?.['application/json']?.schema
  if (requestSchema && body !== undefined) {
    const validate = validateSchema(requestSchema)
    if (!validate(body)) throw new Error(`${operation.operationId} (solicitud): ${ajv.errorsText(validate.errors)}`)
  }
  const headers = { 'X-Request-Id': randomUUID() }
  if (role) headers.Authorization = `Bearer ${role}`
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  if (idempotencyKey) headers['Idempotency-Key'] = idempotencyKey

  const response = await fetch(`${base}${path}`, {
    method: method.toUpperCase(),
    headers,
    body: body !== undefined ? JSON.stringify(body) : undefined,
    signal: AbortSignal.timeout(10000),
  })
  assert.equal(response.status, expected, `${method.toUpperCase()} ${path}: esperaba ${expected}, recibió ${response.status}`)
  assert.equal(response.headers.get('X-Mock-Response'), null, 'El backend persistente no debe emitir X-Mock-Response.')

  const responseDefinition = operation.responses[String(expected)]
  assert.ok(responseDefinition, `Respuesta ${expected} no declarada para ${operation.operationId}.`)
  const resolved = resolve(responseDefinition)
  const content = resolved.content
  const schema = content?.['application/json']?.schema ?? content?.['application/problem+json']?.schema
  if (content?.['application/problem+json']) {
    assert.ok(
      response.headers.get('Content-Type')?.startsWith('application/problem+json'),
      `${operation.operationId} (${expected}): esperaba Content-Type application/problem+json`,
    )
  }
  let data = null
  if (schema) {
    data = await response.json()
    const validate = validateSchema(schema)
    if (!validate(data)) throw new Error(`${operation.operationId} (${expected}): ${ajv.errorsText(validate.errors)}`)
  } else {
    assert.equal(await response.text(), '', 'La respuesta sin contenido contiene un cuerpo.')
  }
  covered.add(`${method} ${template}`)
  checks.push({ operation: operation.operationId, method: method.toUpperCase(), path, status: response.status, schemaValid: true })
  return data
}

// Use a future day (+3 days) so slots are always in the future regardless of clock.
const targetDay = new Date(Date.now() + 3 * 86_400_000)
const dayISO = targetDay.toISOString().slice(0, 10)
const isoWeekday = targetDay.getUTCDay() || 7
const fromRange = `${dayISO}T00:00:00Z`
const toRange = new Date(Date.parse(fromRange) + 2 * 86_400_000).toISOString()

// 1. Create resource
const resource = await callContract('post', '/api/v1/recursos', '/api/v1/recursos', {
  role: 'demo-admin',
  expected: 201,
  body: {
    name: `Recurso Contrato ${randomUUID().slice(0, 8)}`,
    enabled: true,
    timeZone: 'America/Santiago',
    policy: { cancellationNoticeSeconds: 3600, minDurationSeconds: 3600, maxDurationSeconds: 7200, slotDurationSeconds: 3600 },
    weeklySchedule: [{ dayOfWeek: isoWeekday, startLocalTime: '10:00', endLocalTime: '18:00' }],
    attributes: {},
  },
})

// 2-5. Resource reads & admin updates
const resourcePage = await callContract('get', '/api/v1/recursos', '/api/v1/recursos?limit=100', { role: 'demo-user', expected: 200 })
assert.ok(resourcePage.items.some(item => item.id === resource.id), 'El recurso creado debe aparecer en el catálogo.')
await callContract('get', '/api/v1/recursos/{id}', `/api/v1/recursos/${resource.id}`, { role: 'demo-admin', expected: 200 })
const updatedRes = await callContract('patch', '/api/v1/recursos/{id}', `/api/v1/recursos/${resource.id}`, {
  role: 'demo-admin',
  expected: 200,
  body: { expectedVersion: resource.version, name: `${resource.name} Actualizado` },
})
const scheduledRes = await callContract('put', '/api/v1/recursos/{id}/horarios', `/api/v1/recursos/${resource.id}/horarios`, {
  role: 'demo-admin',
  expected: 200,
  body: {
    expectedVersion: updatedRes.version,
    policy: updatedRes.policy,
    weeklySchedule: [{ dayOfWeek: isoWeekday, startLocalTime: '09:00', endLocalTime: '18:00' }],
  },
})
assert.equal(scheduledRes.version, 3)

// 6. Availability
const avail = await callContract(
  'get',
  '/api/v1/recursos/{id}/disponibilidades',
  `/api/v1/recursos/${resource.id}/disponibilidades?from=${encodeURIComponent(fromRange)}&to=${encodeURIComponent(toRange)}`,
  { role: 'demo-user', expected: 200 },
)
assert.ok(avail.availableSlots.length >= 2, 'Se esperaban al menos 2 bloques disponibles.')
const [slot0, slot1] = avail.availableSlots

// 7-12. Reservation lifecycle
const created = await callContract('post', '/api/v1/reservas', '/api/v1/reservas', {
  role: 'demo-user',
  expected: 201,
  idempotencyKey: `verify-${randomUUID()}`,
  body: { resourceId: resource.id, startAt: slot0.startAt, endAt: slot0.endAt, attributes: {} },
})
const ownList = await callContract('get', '/api/v1/reservas', '/api/v1/reservas?limit=100', { role: 'demo-user', expected: 200 })
assert.ok(ownList.items.some(item => item.id === created.id), 'La reserva creada debe persistir en el listado personal.')
await callContract('get', '/api/v1/reservas/{id}', `/api/v1/reservas/${created.id}`, { role: 'demo-user', expected: 200 })
const modified = await callContract('patch', '/api/v1/reservas/{id}', `/api/v1/reservas/${created.id}`, {
  role: 'demo-user',
  expected: 200,
  body: { expectedVersion: created.version, startAt: slot1.startAt, endAt: slot1.endAt },
})
const adminList = await callContract('get', '/api/v1/admin/reservas', `/api/v1/admin/reservas?resourceId=${resource.id}`, {
  role: 'demo-admin',
  expected: 200,
})
assert.ok(adminList.items.some(item => item.id === created.id), 'El listado admin debe incluir la reserva persistida.')
const cancelled = await callContract('post', '/api/v1/reservas/{id}/cancelaciones', `/api/v1/reservas/${created.id}/cancelaciones`, {
  role: 'demo-user',
  expected: 200,
  body: { expectedVersion: modified.version },
})
assert.equal(cancelled.status, 'cancelled')

// 13-14. Closure lifecycle (slot0 is free)
const closure = await callContract('post', '/api/v1/recursos/{id}/bloqueos', `/api/v1/recursos/${resource.id}/bloqueos`, {
  role: 'demo-admin',
  expected: 201,
  body: { startAt: slot0.startAt, endAt: slot0.endAt, reason: 'Verificación de contrato' },
})
await callContract('delete', '/api/v1/recursos/{id}/bloqueos/{closureId}', `/api/v1/recursos/${resource.id}/bloqueos/${closure.id}`, {
  role: 'demo-admin',
  expected: 204,
})

// Error contract checks
await callContract('get', '/api/v1/reservas', '/api/v1/reservas', { role: '', expected: 401 })
await callContract('get', '/api/v1/admin/reservas', '/api/v1/admin/reservas', { role: 'demo-user', expected: 403 })

const byName = (a, b) => a.localeCompare(b)
assert.deepEqual([...covered].sort(byName), documented.sort(byName), 'Todas las operaciones del contrato OpenAPI deben verificarse.')

const destination = new URL('../../../reports/demo/', import.meta.url)
mkdirSync(destination, { recursive: true })
writeFileSync(
  new URL('http-contracts.json', destination),
  JSON.stringify({ checkedAt: new Date().toISOString(), mode: 'persistent', contractVersion: spec.info.version, operations: covered.size, checks }, null, 2) + '\n',
)
console.log(`${covered.size} operaciones y ${checks.length} respuestas HTTP persistidas verificadas contra OpenAPI.`)
