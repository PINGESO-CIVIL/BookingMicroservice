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

function Invoke-Coverage {
    Push-Location $RepoRoot
    try {
        $reportsDir = Join-Path $RepoRoot "reports"
        $frontReportsDir = Join-Path $reportsDir "frontend"
        New-Item -ItemType Directory -Force -Path $frontReportsDir | Out-Null

        Write-Host "Generando cobertura Go (apps/api)..."
        go -C apps/api test -covermode=atomic "-coverpkg=./..." "-coverprofile=../../reports/coverage.out" ./...
        if ($LASTEXITCODE -ne 0) { throw "Fallaron las pruebas Go." }

        $utf8NoBom = [System.Text.UTF8Encoding]::new($false)
        $goCovPath = Join-Path $reportsDir "coverage.out"
        $goCov = (Get-Content $goCovPath) -replace '^bookingms/', 'apps/api/'
        [System.IO.File]::WriteAllLines($goCovPath, $goCov, $utf8NoBom)

        Write-Host "Generando cobertura Frontend (apps/web)..."
        pnpm --dir apps/web test:coverage
        if ($LASTEXITCODE -ne 0) { throw "Fallaron las pruebas de frontend." }

        $lcovPath = Join-Path $frontReportsDir "lcov.info"
        if (Test-Path $lcovPath) {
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
        }
        Write-Host "Reportes de cobertura listos en reports/"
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

    docker run --rm `
        -v "${RepoRoot}:/usr/src" `
        -w /usr/src `
        -e "SONAR_HOST_URL=http://host.docker.internal:9000" `
        -e "SONAR_TOKEN=$token" `
        $ScannerImage
    if ($LASTEXITCODE -ne 0) { throw "El análisis de SonarQube o el Quality Gate falló." }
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
