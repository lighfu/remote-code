param(
    [Parameter(Mandatory)]
    [string]$RemoteCodeConfig
)

$ErrorActionPreference = 'Stop'
$cli = (Get-Command claude).Source
$engine = (& $cli --version) -join "`n"
if ($LASTEXITCODE -ne 0 -or $engine -notmatch '^([0-9]+\.[0-9]+\.[0-9]+)\b' -or [version]$Matches[1] -lt [version]'2.1.325') {
    throw 'Claude Code 2.1.325 or newer is required.'
}

$configPath = (Resolve-Path -LiteralPath $RemoteCodeConfig).Path
$config = Get-Content -LiteralPath $configPath -Raw | ConvertFrom-Json
$port = [int]$config.port
if ($port -lt 1 -or $port -gt 65535) { throw 'The Remote Code server config has an invalid port.' }
$keyPath = Join-Path (Split-Path -Parent $configPath) 'claude-mod.json'
if (!(Test-Path -LiteralPath $keyPath -PathType Leaf)) {
    throw 'Start the current Remote Code server before installing the Claude Code mod.'
}
$keys = Get-Content -LiteralPath $keyPath -Raw | ConvertFrom-Json
if ($keys.modKey -cnotmatch '\A[a-f0-9]{64}\z' -or $keys.proofKey -cnotmatch '\A[a-f0-9]{64}\z') {
    throw 'Remote Code has invalid Claude Code mod credentials.'
}

$pluginName = 'remote-code-bridge'
$marketplaceName = 'remote-code-local'
$marketplace = Join-Path $env:LOCALAPPDATA 'RemoteCode/ClaudeCodeMod'
$source = Join-Path (Split-Path -Parent $PSScriptRoot) 'integrations/claude-code-mod'
$plugin = Join-Path $marketplace "plugins/$pluginName"
foreach ($directory in @("$marketplace/.claude-plugin", "$plugin/.claude-plugin", "$plugin/hooks")) {
    [IO.Directory]::CreateDirectory($directory) | Out-Null
}

foreach ($file in @('hooks/hooks.json', 'hooks/register.js')) {
    Copy-Item -LiteralPath (Join-Path $source $file) -Destination (Join-Path $plugin $file)
}
$connection = @"
export const origin = "http://127.0.0.1:$port";
export const modKey = "$($keys.modKey)";
export const proofKey = "$($keys.proofKey)";
"@
$manifest = Get-Content -LiteralPath (Join-Path $source '.claude-plugin/plugin.json') -Raw | ConvertFrom-Json
$scriptHash = (Get-FileHash -LiteralPath (Join-Path $source 'hooks/register.js') -Algorithm SHA256).Hash
$hookHash = (Get-FileHash -LiteralPath (Join-Path $source 'hooks/hooks.json') -Algorithm SHA256).Hash
$content = [Text.Encoding]::UTF8.GetBytes("$scriptHash`n$hookHash`n$connection")
$revision = [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData($content)).Substring(0, 12).ToLowerInvariant()
$manifest.version = "$($manifest.version)+$revision"
$manifest | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath "$plugin/.claude-plugin/plugin.json" -Encoding utf8NoBOM
$connection | Set-Content -LiteralPath "$plugin/hooks/connection.js" -Encoding utf8NoBOM
@{
    name = $marketplaceName
    owner = @{ name = 'Remote Code' }
    plugins = @(@{ name = $pluginName; source = "./plugins/$pluginName" })
} | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath "$marketplace/.claude-plugin/marketplace.json" -Encoding utf8NoBOM

& $cli plugin validate $plugin
if ($LASTEXITCODE -ne 0) { throw 'Claude Code mod validation failed.' }

$installed = & $cli plugin list --json
if ($LASTEXITCODE -ne 0) { throw 'Could not list installed Claude Code plugins.' }
$pluginID = "$pluginName@$marketplaceName"
$current = ($installed | ConvertFrom-Json) | Where-Object { $_.id -ceq $pluginID -and $_.scope -ceq 'user' }
if (!$current) {
    & $cli plugin install $pluginName --marketplace $marketplace --scope user
    if ($LASTEXITCODE -ne 0) { throw 'Claude Code mod installation failed.' }
} elseif ($current.version -cne $manifest.version) {
    & $cli plugin marketplace update $marketplaceName
    if ($LASTEXITCODE -ne 0) { throw 'Could not refresh the local Claude Code marketplace.' }
    & $cli plugin update $pluginID --scope user
    if ($LASTEXITCODE -ne 0) { throw 'Claude Code mod update failed.' }
}

Write-Host 'Remote Code mod is installed. In an already open Claude Desktop Code chat, run /reload-plugins once.'
Write-Host 'Scan the server connection QR again in Remote Code to enable sending user text to that chat.'
