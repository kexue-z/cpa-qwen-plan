# 账号与额度

[安装](../README.md) · [English README](../README_EN.md)

首次正式发布后，可将 [registry.json](../registry.json) 的原始文件 URL 添加到 `plugins.store-sources`。[官方商店收录](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store)需另行申请。

## 查询额度

从 CPA「OAuth 登录 → 千问 Token Plan」打开连接页。新增账号先填写套餐 Key 和管理密码；已有账号选择「已有账号 → 加载已有账号」。确认浏览器登录的账号与 Key 属于同一套餐。

展开「查询官方额度」，点击授权：

- **千问 AI**：在官方页面确认，连接页会自动更新。
- **阿里云百炼**：复制地址栏中完整的 `http://127.0.0.1:12345/oauth/callback?...`，粘贴到连接页并点击「确认回调」。即使浏览器提示无法连接，也可复制地址。

授权成功后保存，在 CPA「额度管理」刷新余量。

## 更新已有账号

只换 Key：输入同一套餐的新 Key 并保存。只更新授权：留空 Key，重新授权后保存。写入超时时，先检查「认证文件」，避免重复新增。

## 常见问题

| 现象 | 检查项 |
| --- | --- |
| 连接页打不开 | 启用插件和管理面板。反向代理使用同源 HTTPS，保留管理鉴权并转发 `/management.html`、`/v8/management/`、`/v0/resource/plugins/`、`/v0/management/qwen-plan/`。 |
| 回调失效 | 从 CPA 重新发起授权，使用本次回调地址。 |
| 找不到模型 | 确认账号已启用，平台与 Key 匹配。上游返回 401 或 403 时不发布模型；遇到网络错误、超时、5xx 或空目录会在 6 秒总预算内重试一次。短时故障可复用同一账号、平台和 Key 最近 30 分钟的成功目录。缓存仅在内存中，重启后失效。无缓存时回退到 `qplan/auto`，若该模型已排除，目录可能为空。网络恢复后重新加载插件。 |
| 能对话但查不到额度 | 检查订阅、授权有效期、RAM 权限和插件的 HTTPS 出站连接。千问额度授权过期后，加载已有账号、留空 Key、重新授权并保存。额度授权过期不影响套餐 Key 推理。 |

认证文件和 CPA 配置含敏感信息，请限制访问。不要把密钥写进备注；反馈问题时移除账号数据、授权链接、回调地址和请求头。

## 平台规则

个人套餐供本人在编程或智能体工具中交互使用，不支持共享密钥、自动批量调用或用作应用后端。详见[千问使用规范](https://platform.qianwenai.com/docs/token-plan/token-plan-permissions-and-usage)和[百炼使用规范与 RAM 权限](https://help.aliyun.com/zh/model-studio/token-plan-permissions-and-usage)。
