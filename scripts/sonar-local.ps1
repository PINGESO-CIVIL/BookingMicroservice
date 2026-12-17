param(
    [Parameter(Position = 0)]
    [ValidateSet("Init", "Start", "Stop", "Status", "Coverage", "Scan", "Check")]
    [string]$Action = "Check"
)

$ErrorActionPreference = "Stop"
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$ComposeFile = Join-Path $RepoRoot "infra\sonar\compose.yaml"
$QualityDir = Join-Path $RepoRoot ".quality"
$EnvFile = Join-Path $QualityDir "sonar.env"
$ScannerImage = "sonarsource/sonar-scanner-cli:12.3.0.4285_8.1.0@sha256:47956b669bf486bdad919e1cbd0533223515aa0b6d1d31763e5a3754942df6d7"

function Read-EnvMap {
    $map = @{}
    if (-not (Test-Path $EnvFile)) { return $map }
    foreach ($line in Get-Content $EnvFile) {
        $trimmed = $line.Trim()
        if ($trimmed -eq "" -or $trimmed.StartsWith("#")) { continue }
        $parts = $trimmed -split "=", 2
        if ($parts.Length -eq 2) {
            $map[$parts[0].Trim()] = $parts[1].Trim()
        }
    }
    return $map
}

function Invoke-Init {
    if (-not (Test-Path $QualityDir)) {
        New-Item -ItemType Directory -Path $QualityDir | Out-Null
    }
    if (Test-Path $EnvFile) {
        Write-Host "Archivo existente conservado: $EnvFile"
        return
    }
    $bytes = New-Object byte[] 18
    [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    $password = [Convert]::ToBase64String($bytes).Replace("+", "A").Replace("/", "B").Replace("=", "")
    @(
        "SONAR_DB_USER=sonar"
        "SONAR_DB_NAME=sonarqube"
        "SONAR_DB_PASSWORD=$password"
        "SONAR_TOKEN="
    ) | Set-Content -Path $EnvFile -Encoding UTF8
    Write-Host "Configuración inicial creada en $EnvFile"
}

function Invoke-Start {
    Invoke-Init
    docker compose -f $ComposeFile --env-file $EnvFile up -d --wait
    if ($LASTEXITCODE -ne 0) { throw "No se pudo iniciar SonarQube local." }
    Write-Host "SonarQube disponible en http://127.0.0.1:9000 (usuario inicial: admin / admin)"
}

function Invoke-Stop {
    if (-not (Test-Path $EnvFile)) {
        Write-Host "No existe $EnvFile; nada que detener."
        return
    }
    docker compose -f $ComposeFile --env-file $EnvFile stop
}

function Invoke-Status {
    if (-not (Test-Path $EnvFile)) {
        Write-Host "No existe $EnvFile; ejecuta Init o Start primero."
        return
    }
    docker compose -f $ComposeFile --env-file $EnvFile ps
}

function Invoke-ApiCoverage {
    # Run on Linux so SIGTERM triggers Go's coverage flush on normal shutdown.
    $project = "bookingms-coverage-" + [Guid]::NewGuid().ToString("N").Substring(0, 12)
    $previousPassword = $env:BOOKING_DB_PASSWORD
    $env:BOOKING_DB_PASSWORD = [Guid]::NewGuid().ToString("N")
    $composeArgs = @("compose", "--project-name", $project, "--env-file", ".env.example")
    try {
        docker build --target go-deps -f apps/api/Dockerfile -t bookingms/go-deps:coverage .
        if ($LASTEXITCODE -ne 0) { throw "No se pudo preparar Go para las pruebas E2E." }

        docker @composeArgs up -d --wait postgres
        if ($LASTEXITCODE -ne 0) { throw "No se pudo iniciar PostgreSQL para las pruebas E2E." }

        $dsn = "postgres://bookingms:$($env:BOOKING_DB_PASSWORD)@postgres:5432/bookingms?sslmode=disable"
        docker run --rm --network "$($project)_default" `
            --mount "type=bind,source=$RepoRoot,target=/workspace" --workdir /workspace `
            --env "TEST_DATABASE_URL=$dsn" bookingms/go-deps:coverage sh scripts/coverage-api.sh
        if ($LASTEXITCODE -ne 0) { throw "No se pudo generar cobertura del E2E de la API." }
    }
    finally {
        docker @composeArgs down --volumes
        $env:BOOKING_DB_PASSWORD = $previousPassword
    }
}

function Get-AnalysisRevision {
    $revision = git -C $RepoRoot rev-parse HEAD
    if ($LASTEXITCODE -ne 0) { throw "No se pudo identificar el commit para SonarQube." }
    return $revision.Trim()
}

function Test-DirtyWorktree {
    $changes = git -C $RepoRoot status --porcelain
    if ($LASTEXITCODE -ne 0) { throw "No se pudo verificar el estado de Git." }
    return [bool]$changes
}

function Get-CoverageMarker {
    param([string]$Revision, [bool]$Dirty)
    if ($Dirty) { return "$Revision-dirty" }
    return $Revision
}

function Invoke-Coverage {
    Push-Location $RepoRoot
    try {
        $reportsDir = Join-Path $RepoRoot "reports"
        $frontReportsDir = Join-Path $reportsDir "frontend"
        New-Item -ItemType Directory -Force -Path $frontReportsDir | Out-Null

        $revision = Get-AnalysisRevision
        $dirty = Test-DirtyWorktree
        if ($dirty) {
            Write-Warning "Hay cambios sin confirmar en Git; la cobertura reflejará el árbol de trabajo actual."
        }
        $revisionFile = Join-Path $reportsDir "sonar-coverage-commit"
        if (Test-Path -LiteralPath $revisionFile) { Remove-Item -LiteralPath $revisionFile }

        Write-Host "Generando cobertura del binario Go con E2E y PostgreSQL..."
        Invoke-ApiCoverage

        $utf8NoBom = [System.Text.UTF8Encoding]::new($false)
        Write-Host "Generando cobertura Frontend (apps/web)..."
        pnpm --dir apps/web test:coverage
        if ($LASTEXITCODE -ne 0) { throw "Fallaron las pruebas de frontend." }

        $lcovPath = Join-Path $frontReportsDir "lcov.info"
        if (-not (Test-Path $lcovPath)) { throw "Vitest no generó el reporte LCOV." }
        $lcov = Get-Content $lcovPath | ForEach-Object {
            if ($_ -match '^SF:(.+)$') {
                $pathNorm = ($Matches[1] -replace '\\', '/')
                if ($pathNorm.StartsWith('src/')) {
                    "SF:apps/web/$pathNorm"
                } else {
                    "SF:$pathNorm"
                }
            } else {
                $_
            }
        }
        [System.IO.File]::WriteAllLines($lcovPath, $lcov, $utf8NoBom)
        if ((Get-AnalysisRevision) -ne $revision) { throw "HEAD cambió durante la generación de cobertura." }
        $marker = Get-CoverageMarker -Revision $revision -Dirty (Test-DirtyWorktree)
        [System.IO.File]::WriteAllText($revisionFile, $marker, $utf8NoBom)
        Write-Host "Reportes de cobertura listos para $marker."
    }
    finally {
        Pop-Location
    }
}

function Invoke-Scan {
    $envMap = Read-EnvMap
    $token = $env:SONAR_TOKEN
    if ([string]::IsNullOrWhiteSpace($token)) {
        $token = $envMap["SONAR_TOKEN"]
    }
    if ([string]::IsNullOrWhiteSpace($token)) {
        throw "Falta SONAR_TOKEN. Genera un token en http://127.0.0.1:9000 y guárdalo en $EnvFile (SONAR_TOKEN=...) o en `$env:SONAR_TOKEN."
    }

    $revision = Get-AnalysisRevision
    $dirty = Test-DirtyWorktree
    $expectedMarker = Get-CoverageMarker -Revision $revision -Dirty $dirty
    $revisionFile = Join-Path $RepoRoot "reports/sonar-coverage-commit"
    if (-not (Test-Path $revisionFile) -or (Get-Content $revisionFile -Raw).Trim() -ne $expectedMarker -or
        -not (Test-Path (Join-Path $RepoRoot "reports/coverage.out")) -or
        -not (Test-Path (Join-Path $RepoRoot "reports/frontend/lcov.info"))) {
        throw "Genera la cobertura actual ejecutando Coverage o Check antes de escanear."
    }

    if ($dirty) {
        Write-Warning "Hay cambios sin confirmar en Git; el análisis local se ejecutará sobre el árbol de trabajo actual."
    }

    $scannerArgs = @()
    if (-not $dirty) {
        $scannerArgs += "-Dsonar.scm.revision=$revision"
    }

    $previousToken = $env:SONAR_TOKEN
    try {
        $env:SONAR_TOKEN = $token
        docker run --rm `
            -v "$($RepoRoot):/usr/src" `
            -w /usr/src `
            -e "SONAR_HOST_URL=http://host.docker.internal:9000" `
            -e SONAR_TOKEN `
            $ScannerImage @scannerArgs
        if ($LASTEXITCODE -ne 0) { throw "El análisis de SonarQube o el Quality Gate falló." }
    }
    finally {
        $env:SONAR_TOKEN = $previousToken
    }
}

switch ($Action) {
    "Init"     { Invoke-Init }
    "Start"    { Invoke-Start }
    "Stop"     { Invoke-Stop }
    "Status"   { Invoke-Status }
    "Coverage" { Invoke-Coverage }
    "Scan"     { Invoke-Scan }
    "Check"    { Invoke-Coverage; Invoke-Scan }
}
