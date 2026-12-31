# Backend de reservas

BookingMS expone las 14 operaciones del contrato con lógica real persistida en PostgreSQL (Hito 2). El ejecutable Go vive en `cmd/api`. El contenedor definido en `Dockerfile.migrate` ejecuta Goose directamente.

## Capas

```mermaid
flowchart LR
    Entrypoint["cmd/api"] --> Handler["internal/api"]
    Entrypoint --> Store["internal/store"]
    Entrypoint --> Servicio["internal/service"]
    Handler --> Servicio
    Servicio --> Puerto["Interfaces del servicio"]
    Store -. implementa .-> Puerto
    Store --> Postgres["PostgreSQL de BookingMS"]
    Store --> Notificaciones["Notificaciones (G10)"]
```

- **Handler:** enruta, valida la entrada HTTP y JWT/JWKS, y traduce resultados y fallas a RFC 9457 (`application/problem+json`).
- **Service:** aplica reglas de negocio, disponibilidad, políticas y coordinación de casos de uso sin depender de HTTP ni SQL.
- **Store:** implementa la persistencia transaccional en PostgreSQL (`sqlc` en `internal/repository/`), auditoría en `bookingms.audit_log`, idempotencia y el cliente HTTP de Notificaciones (timeout de 5 s).
- **Tipos:** `internal/service/domain` contiene el modelo y las reglas puras del dominio. `internal/service/demo` reúne los DTOs compartidos con el store y el transporte. El punto de entrada inyecta los adaptadores.

## Propiedad de datos y dependencias

| Dato                                                           | Responsable          | Uso actual                                                                           |
| -------------------------------------------------------------- | -------------------- | ------------------------------------------------------------------------------------ |
| Reservas, recursos reservables, horarios, bloqueos y políticas | Agenda (BookingMS)   | Persistencia real en PostgreSQL (`bookingms.*`) con auditoría y exclusividad `gist`. |
| Envío del correo de confirmación de una nueva reserva          | Notificaciones (G10) | Llamada HTTP vía `NOTIFICACIONES_URL` con timeout de 5 s y rollback si G10 falla.    |

### Proveedores del Hito 3

- [Notificaciones 1.1.0](../../contracts/externos/notificaciones.yaml). Configurar `NOTIFICACIONES_URL` con la URL base del proveedor. Ejecutar `pnpm codegen:externos` desde la raíz para regenerar el cliente. La confirmación reenvía el JWT, X-Request-Id e Idempotency-Key y exige HTTP 200 o 201 con estado pendiente o enviado.
- [Usuarios y Roles 0.2.0](../../contracts/externos/usuarios-y-roles.yaml). La biblioteca keyfunc obtiene las claves públicas desde `AUTH_JWKS_URL` por HTTPS. Los tipos del cliente de sesiones del frontend se generan desde este contrato con `pnpm codegen:externos`. Configurar también `BOOKING_JWT_ISSUER`, `BOOKING_JWT_AUDIENCE` y `AUTH_COOKIE_NAME`.

### Entorno local completo

El Compose de la raíz levanta el frontend y backend de BookingMS, sus migraciones y PostgreSQL, Usuarios y Roles con su propia base, el proxy HTTPS de JWKS y Prism para Notificaciones.

Desde Git Bash, con los archivos locales generados durante la prueba de identidad:

```bash
docker compose --env-file .env --env-file .env.usuarios-roles.local up -d --build --wait
curl -fsS http://127.0.0.1:5190/healthz
curl -fsS http://127.0.0.1:5191/readyz
```

Para habilitar las dos cuentas de prueba, carga los roles mediante la API de Usuarios y Roles. Desde Git Bash, ingresa la contraseña documentada de `admin@dev.local` cuando se solicite:

```bash
read -rsp 'Contraseña del administrador de prueba: ' IDENTIDAD_ADMIN_PASSWORD
printf '\n'
IDENTIDAD_ADMIN_PASSWORD="$IDENTIDAD_ADMIN_PASSWORD" node apps/web/scripts/preparar-roles-agenda.mjs
unset IDENTIDAD_ADMIN_PASSWORD
```

Inicia sesión en http://127.0.0.1:5190 con `usuario@dev.local` o `admin@dev.local`. Los permisos de las cuentas se agregan a través de sus roles, conservando los roles que ya tengan. Si configuraste otro origen en `FRONTEND_URL`, usa ese mismo origen para el navegador y exporta la variable antes de ejecutar el script.

Para probar reservas con Prism, configura `NOTIFICACIONES_DEMO_DESTINATARIO=agenda@example.test` en `.env`. El JWT de esta versión del proveedor no incluye correo.

[Usuarios de prueba del proveedor](https://github.com/PINGESO-CIVIL/usuarios-roles/blob/7ff3f26/docs/jwt-de-prueba.md)

La validación con Notificaciones real sigue pendiente. [Notificaciones #13](https://github.com/PINGESO-CIVIL/notificaciones/issues/13)

## Modelos iniciales

| Tipo                         | Propósito                                                                                             |
| ---------------------------- | ----------------------------------------------------------------------------------------------------- |
| `Resource`                   | Recurso exclusivo con ámbito, habilitación, zona horaria y referencia opcional al catálogo externo.   |
| `Reservation`                | Reserva de un único recurso, responsable, intervalo, estado, plazo aceptado y versión.                |
| `IdentityReference`          | Referencia externa por emisor (`Issuer`) y sujeto (`Subject`), sin duplicar perfiles ni credenciales. |
| `Interval`                   | Instantes de inicio y fin con semántica `[inicio, fin)`.                                              |
| `ReservationStatus`          | Estados `confirmed` y `cancelled`; sin estados pendientes ni expiración automática.                   |
| `CancellationPolicySnapshot` | Plazo original (`Notice`) y referencia a la versión de política aceptada al confirmar.                |
| `ExternalReference`          | Identificador del recurso dentro de un catálogo externo opcional.                                     |

Los modelos no incluyen etiquetas JSON ni BSON. Los identificadores son cadenas opacas; esto no fija UUID, ObjectID ni un formato de almacenamiento. Las migraciones definen el esquema de PostgreSQL. `Notice` es una duración Go, no una unidad ni formato público de API o almacenamiento. El servicio calculará el límite como `Interval.Start - Notice` y garantizará que el plazo aceptado no cambie.

`Attributes` contiene datos específicos del contexto; su esquema y validación se implementarán explícitamente antes de admitir escrituras. No permite cambiar estados, permisos, políticas u ocupación por medio de campos adicionales. Los mapas deben copiarse al aplicar cambios para no modificar accidentalmente la versión original.

Los campos exportados son representación de datos, no una garantía de validez. Los servicios deberán proteger responsable y plazo de cancelación, validar estados e intervalos y coordinar transacciones; `Version` por sí solo no impide escrituras concurrentes. No se añaden métodos de creación, modificación ni cancelación en esta etapa.

No se modelan todavía horarios recurrentes, excepciones, selección de políticas ni contratos de auditoría: sus detalles pendientes se mantienen en la especificación. Tampoco se crea una entidad de asignación separada, porque `Reservation.ResourceID` representa la relación uno a uno acordada.

## Verificación local

Desde `apps/api`, ejecutar `go test ./...` y `go vet ./...`. Para arrancar con `go run ./cmd/api` fuera de Compose, exportar las variables indicadas en `.env.example` y aplicar previamente las migraciones a la base propia. La API escucha en el puerto 8080 y termina si la configuración obligatoria está incompleta.

En Compose, la API escucha en 8080 dentro del contenedor y se publica en [5191](http://127.0.0.1:5191/healthz). Goose aplica las migraciones de `db/migrations/` previamente. Con `API_ENV=dev`, [Swagger](http://127.0.0.1:5191/api/docs) sirve el contrato.

- [Contrato OpenAPI](../../contracts/openapi.yaml)
- [Modos de falla y verificaciones](../../docs/modos-de-falla.md)

Con Compose saludable, ejecutar `go test -count=1 ./e2e` con `BOOKING_E2E_API_URL=http://127.0.0.1:5191` (o sin esa variable para levantar PostgreSQL con Testcontainers). La prueba E2E compila y ejecuta el binario real y compara el reporte determinista con el golden de `e2e/testdata/flujo-persistido.golden.md`.

La comprobación de disponibilidad usa la consulta de sqlc de `db/queries/health.sql`. `make sqlc` regenera el repositorio. La prueba con Testcontainers levanta PostgreSQL, aplica Goose y comprueba que la base pasa a estar disponible tras la migración.

Para consumir la sesión de Usuarios y Roles, configurar `AUTH_JWKS_URL`, `AUTH_COOKIE_NAME`, `BOOKING_JWT_ISSUER` y `BOOKING_JWT_AUDIENCE` con los valores oficiales. En `dev`, dejar las cuatro variables vacías para la demo. En `test` y `prod` son obligatorias. Agenda está preparado para validar un JWT RS256 con expiración, sujeto y permisos en la lista `permissions`. Quedan por confirmar con Usuarios y Roles el contenido de la cookie y el formato de los permisos. El emisor debe configurar la cookie con `HttpOnly`, `Secure` y `SameSite=Lax`.
