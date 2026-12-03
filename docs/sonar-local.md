# Análisis de calidad con SonarQube local

## 1. Por qué se migró de SonarCloud/GitHub Actions a SonarQube local

El DAS (§6 y §7) plantea originalmente ejecutar el análisis de SonarQube/SonarCloud dentro del pipeline de GitHub Actions (`.github/workflows/ci.yml`) usando los secretos `SONAR_TOKEN` y `SONAR_HOST_URL`.

Al traspasar los repositorios del curso a la organización `PINGESO-CIVIL` en GitHub, la integración de SonarCloud con la organización presentó dificultades operativas con los permisos y variables. Frente a esto, el equipo docente y ayudantía indicó que lo relevante es obtener los resultados reales del análisis (bugs, vulnerabilidades, _security hotspots_, duplicación y cobertura), autorizando a cada grupo a resolver la ejecución mediante una instancia local de SonarQube aunque no quede automatizada en GitHub Actions.

En consecuencia, en este repositorio se tomaron las siguientes decisiones documentadas:

1. Se retiraron los pasos `SonarSource/sonarqube-scan-action` y `SonarSource/sonarqube-quality-gate-action` de `.github/workflows/ci.yml`, manteniendo activos en CI el resto de los controles (`calidad`, `seguridad` e `imagen`).
2. Se comentó `sonar.organization=pingeso-civil` en `sonar-project.properties`, ya que es una propiedad exclusiva de SonarCloud y no aplica en SonarQube Community local.
3. Se incorporó una infraestructura local exclusiva para SonarQube (`infra/sonar/compose.yaml`) junto con el script `scripts/sonar-local.ps1` para generar las coberturas y ejecutar el escáner de forma reproducible.

---

## 2. Condiciones previas para ejecutar el script

Para utilizar `scripts/sonar-local.ps1` deben cumplirse los siguientes requisitos:

- **Sistema operativo y shell:** Windows 10/11 con **PowerShell 5.1 o superior** (el script está escrito en PowerShell y resuelve rutas y codificación UTF-8 sin BOM específicas de Windows).
- **Docker Desktop (en modo Linux):** Motor Docker y Docker Compose v2 activos. No es necesario instalar Java ni `sonar-scanner` en Windows, ya que tanto el servidor SonarQube como `sonar-scanner-cli` se ejecutan en contenedores Docker.
- **Go (`1.26.11`):** Disponible en `PATH` para ejecutar las pruebas y generar la cobertura del backend (`apps/api`).
- **Node.js (`22.22.0`) y `pnpm` (`10.13.1`):** Con las dependencias instaladas desde la raíz (`pnpm install --frozen-lockfile --ignore-scripts`) para generar la cobertura del frontend (`apps/web`).
- **Puerto disponible:** El puerto `127.0.0.1:9000` debe estar libre en el equipo local.

---

## 3. Archivos involucrados

- `infra/sonar/compose.yaml`: Levanta `sonarqube:26.10.0.133078-community` y su base `postgres:17.11-alpine3.23` (ambos fijados por digest) en un proyecto Compose separado del `docker-compose.yaml` de la aplicación.
- `.quality/sonar.env` _(excluido de Git en `.gitignore`)_: Almacena credenciales locales de la base PostgreSQL de SonarQube y el `SONAR_TOKEN`.
- `sonar-project.properties`: Define la clave del proyecto (`sonar.projectKey`), carpetas fuente (`apps/api`, `apps/web/src`, `apps/web/scripts`), pruebas, exclusiones (`**/repository/**`, `**/*.gen.go`, `**/*_test.go`, `apps/web/src/componentes/ui/**`), rutas de reportes de cobertura (`reports/coverage.out` y `reports/frontend/lcov.info`) y espera del Quality Gate (`sonar.qualitygate.wait=true`).
- `scripts/sonar-local.ps1`: Automatiza el ciclo completo de inicialización, cobertura y escaneo.

---

## 4. Cómo ejecutar `scripts/sonar-local.ps1`

Todos los comandos se ejecutan desde la **raíz del repositorio** en PowerShell.

### Paso 1: Levantar la instancia local de SonarQube

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\sonar-local.ps1 Start
```

Este comando crea `.quality/sonar.env` si aún no existe (con una contraseña aleatoria para PostgreSQL), levanta los contenedores y espera hasta que `http://127.0.0.1:9000/api/system/status` responda `UP`.

### Paso 2: Configuración inicial en la web (solo la primera vez)

1. Abre **http://127.0.0.1:9000** en el navegador.
2. Inicia sesión con usuario `admin` y contraseña `admin`, y define una nueva contraseña cuando se solicite.
3. Crea un proyecto manual (**Create a local project**) cuya **Project Key** coincida exactamente con `sonar.projectKey` en `sonar-project.properties` (por ejemplo, `PINGESO-CIVIL_BookingMicroservice`, o el identificador que el equipo configure en ambos sitios).
4. En **Locally → Generate a project token**, genera un token de análisis y cópialo en `.quality/sonar.env`:
   ```env
   SONAR_TOKEN=sqp_tu_token_aqui
   ```

### Paso 3: Generar coberturas y ejecutar el análisis completo

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\sonar-local.ps1 Check
```

Confirma tus cambios en Git antes de ejecutar `Check`. El script asocia ambos reportes al SHA de `HEAD`.

El subcomando `Check` ejecuta dos etapas en orden:

1. **`Coverage`:**
   - Ejecuta el E2E con PostgreSQL en Docker. La prueba compila la API con `go build -cover`, arranca el binario con `GOCOVERDIR` y lo detiene con SIGTERM para guardar los contadores. `go tool covdata textfmt` genera `reports/coverage.out` con rutas relativas al repositorio.
   - Corre `pnpm --dir apps/web test:coverage`, normaliza las rutas Windows (`SF:src\...` → `SF:apps/web/src/...`) en `reports/frontend/lcov.info` y guarda sin BOM.
2. **`Scan`:**
   - Lee `SONAR_TOKEN` (desde `$env:SONAR_TOKEN` o `.quality/sonar.env`) y ejecuta `sonarsource/sonar-scanner-cli` para el SHA de Git asociado a los reportes vía Docker apuntando a `http://host.docker.internal:9000`, esperando la evaluación del Quality Gate.

### Otros subcomandos disponibles

| Subcomando | Qué realiza                                                                                   |
| ---------- | --------------------------------------------------------------------------------------------- |
| `Init`     | Genera `.quality/sonar.env` sin sobrescribir uno existente.                                   |
| `Start`    | Inicia SonarQube local y espera a que quede saludable.                                        |
| `Status`   | Muestra el estado de los contenedores en `infra/sonar/compose.yaml`.                          |
| `Coverage` | Genera y normaliza `reports/coverage.out` y `reports/frontend/lcov.info` sin enviar análisis. |
| `Scan`     | Envía el análisis a SonarQube usando los reportes ya generados.                               |
| `Check`    | Ejecuta `Coverage` seguido de `Scan`.                                                         |
| `Stop`     | Detiene los contenedores conservando los volúmenes con el historial y tokens.                 |

> **Importante:** Para detener SonarQube usa siempre `Stop` (`docker compose ... stop`). **No ejecutes `docker compose down -v`** sobre `infra/sonar/compose.yaml`, ya que eliminaría los volúmenes de base de datos, el proyecto configurado, el historial de análisis y los tokens.

---

## 5. Cómo y dónde leer los resultados de la evaluación

1. **En la terminal (resultado del escáner):**
   Al terminar `Check` o `Scan`, el escáner espera al Quality Gate (`sonar.qualitygate.wait=true`) e informa en consola si el estado es `PASSED` o `FAILED`, junto con la URL directa del análisis.

2. **En la interfaz web (`http://127.0.0.1:9000`):**
   Ingresa al proyecto en el dashboard y revisa las siguientes pestañas (útiles también para las capturas de evidencia):
   - **Overview (Resumen):** Muestra el estado del **Quality Gate**, la **fecha y hora del análisis**, resumen de bugs/vulnerabilidades/code smells, cobertura y duplicación.
   - **Issues:** Lista detallada de bugs, vulnerabilidades y code smells por archivo y línea en `apps/api` y `apps/web/src`.
   - **Security Hotspots:** Puntos sensibles que requieren revisión y justificación manual antes de marcarlos como revisados.
   - **Measures → Coverage / Duplications:** Desglose porcentual de cobertura de pruebas (combinando Go y React) y duplicación por archivo/directorio.

### Umbrales de referencia del DAS (§6 y Hito 2)

- **Quality Gate (código nuevo / proyecto):** `0` bugs nuevos, `0` vulnerabilidades nuevas, `100%` de _security hotspots_ revisados, duplicación `< 3%` y cobertura `≥ 60%`.
