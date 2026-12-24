#requires -Version 7.2
$ErrorActionPreference='Stop'
Set-Location (Split-Path $PSScriptRoot)
$v=(Get-Content VERSION -Raw).Trim()
if ($v -notmatch '^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$') {throw 'Invalid VERSION'}
if ($env:GITHUB_REF_TYPE -eq 'tag') {
    if ($env:GITHUB_REF_NAME -cne "v$v") {throw 'Tag and VERSION differ'}
    $latest = Select-String -Path CHANGELOG.md -Pattern '^## ' | Select-Object -First 1
    if ($latest.Line -notmatch "^## $([regex]::Escape($v))(?=[ （(]|$)") {throw "Add a '## $v' entry at the top of CHANGELOG.md"}
}
$os=go env GOOS; $arch=go env GOARCH
if ($os -notin 'windows','linux' -or $arch -ne 'amd64'){throw 'Unsupported target'}
$ext=if ($os -eq 'windows') {'dll'}else{'so'}
$lib="qwen-plan.$ext"
$zip="qwen-plan_${v}_${os}_${arch}.zip"
$env:CGO_ENABLED='1'
$env:GOAMD64='v1'
$env:CGO_CFLAGS='-O2 -g -march=x86-64'
New-Item dist -ItemType Directory -Force | Out-Null
go build -mod=readonly -trimpath -buildvcs=false -buildmode=c-shared -ldflags='-s -w' -o "dist/$lib" .
if ($LASTEXITCODE) {throw 'Build failed'}
$notices=foreach ($module in 'github.com/TogetherWeOwn/cliproxy-provider-kit','github.com/router-for-me/CLIProxyAPI/v8','github.com/MoeForge/moego') {
    $dir=go list -m -f '{{.Dir}}' $module
    if ($LASTEXITCODE) {throw 'Module not found'}
    $module; Get-Content -Raw (Join-Path $dir LICENSE)
}
$notices += 'Go runtime and standard library'
$notices += Get-Content -Raw (Join-Path (go env GOROOT) LICENSE)
$notices | Set-Content dist/THIRD_PARTY.txt
Compress-Archive -Path "dist/$lib",LICENSE,dist/THIRD_PARTY.txt -DestinationPath "dist/$zip" -Force
$archive=[IO.Compression.ZipFile]::OpenRead("$PWD/dist/$zip")
try {
    if ($archive.Entries.Count -ne 3 -or !$archive.GetEntry($lib) -or !$archive.GetEntry('LICENSE') -or !$archive.GetEntry('THIRD_PARTY.txt')) {throw 'Invalid archive layout'}
    $stream=$archive.GetEntry($lib).Open()
    try {if ((Get-FileHash -InputStream $stream).Hash -ne (Get-FileHash "dist/$lib").Hash) {throw 'Archive verification failed'}} finally {$stream.Dispose()}
} finally {$archive.Dispose()}
"$((Get-FileHash dist/$zip).Hash.ToLower())  $zip`n" | Set-Content dist/checksums.txt -NoNewline -Encoding ascii
