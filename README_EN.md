# Qwen Token Plan for CLIProxyAPI

[中文](README.md) | English · [Changelog](CHANGELOG.md)

A [CLIProxyAPI (CPA)](https://github.com/router-for-me/CLIProxyAPI) plugin for personal Token Plan subscriptions on Qianwen AI and Alibaba Cloud Model Studio in mainland China. Responses requests are forwarded natively to the upstream Responses API (`/v1/responses`, including streaming); Chat Completions requests use `/v1/chat/completions`. **Use the plan key for chat. OAuth is only needed for quota checks.**

## Install

Use a CPA build with dynamic plugin support. Build from source or download a trusted [release](https://github.com/kexue-z/cpa-qwen-plan/releases) and verify its SHA-256 against `checksums.txt`. Copy the library into the CPA working directory:

| Platform | Path |
| --- | --- |
| Windows amd64 | `plugins/windows/amd64/qwen-plan.dll` |
| Linux amd64 (glibc) | `plugins/linux/amd64/qwen-plan.so` |

Merge this into `config.yaml` and restart CPA:

```yaml
plugins:
  enabled: true
  dir: plugins
  configs:
    qwen-plan:
      enabled: true
```

## Connect

1. In CPA, open **OAuth Login → 千问 Token Plan**. Switch to **English** at the top right if needed. Select the provider, enter your `sk-sp-` plan key and CPA management password, then click **Save API key**.
2. In your client, enter the CPA base URL (e.g. `http://127.0.0.1:8317/v1`) and a **CPA client key**. Choose a model starting with `qplan/` from CPA's model list. Never enter your plan key or management password in the client.

[Quota, key rotation, troubleshooting and provider terms (Chinese)](docs/platforms.md)

## Build from source

Use the Go version specified in [go.mod](go.mod), set `CGO_ENABLED=1` and configure a C compiler. On Windows use MinGW-w64 or LLVM-MinGW (`CC=clang`). Run on the target platform:

```sh
go test ./...
go build -buildmode=c-shared -o qwen-plan.so .
```

On Windows, change the output filename to `qwen-plan.dll`.

[MIT](LICENSE) · Authorization and quota code adapted in part from [l0w3l/cliproxyapi-qwencloud-provider](https://github.com/l0w3l/cliproxyapi-qwencloud-provider/tree/3f637e5565299ea32b8e23fc1d539c2e57e52f4f).
