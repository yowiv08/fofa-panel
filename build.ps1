[CmdletBinding()]
param([switch]$SkipInstall)

$ErrorActionPreference = 'Stop'
$projectDirectory = $PSScriptRoot

function Assert-CommandSucceeded([string]$Step) {
    if ($LASTEXITCODE -ne 0) { throw "$Step failed (exit $LASTEXITCODE)" }
}

Push-Location -LiteralPath (Join-Path $projectDirectory 'web')
try {
    if (-not $SkipInstall) {
        corepack pnpm@10.28.2 install --frozen-lockfile --ignore-scripts
        Assert-CommandSucceeded 'Install frontend dependencies'
    }
    corepack pnpm@10.28.2 typecheck
    Assert-CommandSucceeded 'Check frontend types'
    corepack pnpm@10.28.2 build
    Assert-CommandSucceeded 'Build frontend'
}
finally { Pop-Location }

Push-Location -LiteralPath $projectDirectory
try {
    New-Item -ItemType Directory -Path (Join-Path $projectDirectory 'bin') -Force | Out-Null
    go build -o bin/fofa-panel-ui.exe .
    Assert-CommandSucceeded 'Build Go application with embedded frontend'
    Write-Host 'Built bin/fofa-panel-ui.exe. Start it with -addr and -data for your instance.'
}
finally { Pop-Location }
