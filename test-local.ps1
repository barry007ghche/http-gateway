# Run from PowerShell. Only the gouqi-gateway-local Compose project is affected.
$ErrorActionPreference = 'Stop'
function Invoke-TestStep {
    param([string]$Tool, [string[]]$Arguments)
    & $Tool @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$Tool failed ($LASTEXITCODE)" }
}
$oldOS=$env:GOOS
$oldCGO=$env:CGO_ENABLED
Push-Location $PSScriptRoot
try {
    Invoke-TestStep python @('tools/routes.py')
    Invoke-TestStep go @('test','-count=1','-cover','./...')
    Invoke-TestStep go @('vet','./...')
    $env:CGO_ENABLED='0'
    $env:GOOS='linux'
    Invoke-TestStep go @('build','-o','bin/gateway','./cmd/http-gateway')
    Invoke-TestStep go @('build','-o','bin/fixture','./tests/fixture')
    Invoke-TestStep docker @('compose','-f','deploy/local/compose.yaml','up','-d','--build','--force-recreate')
    Invoke-TestStep python @('tests/integration.py')
    & ./tests/tls.ps1
} finally {
    $env:GOOS=$oldOS
    $env:CGO_ENABLED=$oldCGO
    Pop-Location
}
