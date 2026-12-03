# Flujo E2E persistido sobre binario real

- Salud HTTP: 200 (persistent=true)
- PostgreSQL listo: 200
- Creación de recurso por usuario común: 403 (FORBIDDEN, rfc9457=true)
- Creación de recurso por admin: 201
- Fallo G10: 503 (SERVICE_UNAVAILABLE, rfc9457=true, reservas tras rollback=0)
- Creación tras recuperación G10: 201
- Replay idempotente: 201 (mismo ID=true)
- Conflicto de Idempotency-Key: 409 (IDEMPOTENCY_KEY_CONFLICT)
- Concurrencia (5 goroutines mismo bloque): creadas=1, conflictos=4
- Deshabilitar recurso con reservas confirmadas (REQ-012): 409 (RESOURCE_SCHEDULE_CONFLICT)
- Bloqueo sobre reserva confirmada (REQ-012): 409 (RESOURCE_SCHEDULE_CONFLICT)
- Reprogramación encadenada (PATCH): 200 (version=2)
- Cancelación con versión obsoleta: 409 (RESERVATION_VERSION_CONFLICT)
- Cancelación con versión vigente: 200 (status=cancelled, version=3)
- Replay idempotente de cancelación: 200 (version=3)
- Aislamiento entre usuarios (reserva ajena): 404 (RESERVATION_NOT_FOUND)
