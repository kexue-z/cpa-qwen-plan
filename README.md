# 千问 Token Plan for CLIProxyAPI

中文 | [English](README_EN.md) · [更新记录](CHANGELOG.md)

为 [CLIProxyAPI（CPA）](https://github.com/router-for-me/CLIProxyAPI) 接入千问 AI 和阿里云百炼国内站个人版 Token Plan。Responses 请求原生转发到上游 Responses API（`/v1/responses`，含流式），Chat Completions 请求走 `/v1/chat/completions`。**推理用套餐 Key，查额度才需要 OAuth。**

## 安装

使用支持动态插件的 CPA。从源码构建，或下载可信的[发行包](https://github.com/kexue-z/cpa-qwen-plan/releases)并按 `checksums.txt` 核对 SHA-256。将动态库放入 CPA 工作目录：

| 平台 | 路径 |
| --- | --- |
| Windows amd64 | `plugins/windows/amd64/qwen-plan.dll` |
| Linux amd64（glibc） | `plugins/linux/amd64/qwen-plan.so` |

将以下配置合并到 `config.yaml`，重启 CPA：

```yaml
plugins:
  enabled: true
  dir: plugins
  configs:
    qwen-plan:
      enabled: true
```

## 连接

1. 在 CPA「OAuth 登录 → 千问 Token Plan」打开连接页，选择平台，填写 `sk-sp-` 套餐 Key 和 CPA 管理密码，点击「保存 API Key」。右上角可切换中英文。
2. 客户端填写 CPA 地址（如 `http://127.0.0.1:8317/v1`）和 **CPA 客户端 Key**，从 CPA 返回的模型列表中选择以 `qplan/` 开头的模型。不要将套餐 Key 或管理密码填入客户端。

[查额度、更换 Key、常见问题与平台规则](docs/platforms.md)

## 从源码构建

按 [go.mod](go.mod) 安装 Go，启用 `CGO_ENABLED=1` 并配置 C 编译器。Windows 可用 MinGW-w64 或 LLVM-MinGW（`CC=clang`）。在目标平台执行：

```sh
go test ./...
go build -buildmode=c-shared -o qwen-plan.so .
```

Windows 将输出文件名改为 `qwen-plan.dll`。

[MIT](LICENSE) · 部分授权和额度实现改编自 [l0w3l/cliproxyapi-qwencloud-provider](https://github.com/l0w3l/cliproxyapi-qwencloud-provider/tree/3f637e5565299ea32b8e23fc1d539c2e57e52f4f)。
