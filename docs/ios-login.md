# iOS 的 Apple 与 Google 登录

iOS 调用现有 Webchat 进程。Apple 和 Google 登录只请求 `openid`，不会获取用户的邮箱、通讯录或日历。访问 [Gmail 和 Google 日历](ios-connectors.md) 仍要单独连接。GitHub、Apple、Google 的账号互相独立，原有 GitHub 历史继续通过 GitHub 访问。

## 服务配置

下表中的域名应与 `WEBCHAT_ORIGIN` 和 iOS 的 `AGENT_HOST` 一致。只在服务端配置密钥，禁止把真实值写入源码、日志或应用包。每个提供方需要同时配置两项变量，缺少任一项都会让该登录入口返回 501。保留原有 GitHub 配置。

| 服务 | Webchat 环境变量 | 注册的 HTTPS 回调 |
| --- | --- | --- |
| [Google Web OAuth](https://developers.google.com/identity/openid-connect/openid-connect) | `WEBCHAT_GOOGLE_LOGIN_CLIENT_ID`、`WEBCHAT_GOOGLE_LOGIN_CLIENT_SECRET` | `https://<主机>/auth/google/login/callback` |
| [通过 Apple 登录](https://developer.apple.com/help/account/capabilities/configure-sign-in-with-apple-for-the-web/) | `WEBCHAT_APPLE_CLIENT_ID`、`WEBCHAT_APPLE_CLIENT_SECRET` | `https://<主机>/auth/apple/login/callback` |

- Google 使用 Web 应用客户端。和连接器使用的 `WEBCHAT_GOOGLE_CLIENT_ID` 分开管理。授权请求不强制用户重新登录，能否直接选账号取决于系统浏览器的登录状态和 Google 的验证要求。
- Apple 在开发者后台将 Services ID 关联到启用了「通过 Apple 登录」的主 App ID，注册域名和返回地址。客户端 ID 为 Services ID，客户端密钥为对应的已签名 JWT，需在过期前轮换。不要把 Apple 私钥放入客户端密钥字段。
- 沿用 `WEBCHAT_DATA_KEY`。使用已有 Webchat 发布流程在启动前应用内嵌迁移 `005_social_identities.sql`，即使暂时关闭新登录也不能跳过。身份表仅保存提供方和稳定用户标识的带密钥摘要及其内部用户编号，强制逐行隔离。更换数据密钥会影响身份映射和已有数据解密。
- 同步实际承载域名的 Cloudflare Worker，保持手动处理重定向、禁止缓存、保留 `Set-Cookie`。禁止记录认证头、请求体、回调查询串和回跳地址。授权流程和会话留在单个 Webchat 进程内，重启后需要重新登录。

## 请求与验收

1. 应用以 JSON 提交 `POST /v1/auth/start`，包含提供方和本机随机校验值的 SHA-256 摘要。系统浏览器访问授权页，流程有效期为十分钟。
2. 仅接收 Google 的 `GET /auth/google/login/callback` 与 Apple 的 `POST /auth/apple/login/callback`。回调验证状态后跳转到 `personalagent-login://oauth/complete`，只带状态和最多两分钟有效的一次性票据，或取消、失败标记。
3. 应用通过 `POST /v1/auth/finish` 交回状态、票据和原校验值。两个 POST 接口都要求精确匹配的 `Origin`。后端交换授权码并验证身份令牌，再签发 Webchat 会话。应用使用 `GET /v1/session` 复核后才保存会话。
4. 本地运行 `bash deploy/check-webchat.sh` 和 `node --test web/test/worker.test.js`。测试使用独立的临时 PostgreSQL、模拟提供方和本地签发的测试令牌。上线后另用测试账号核对已有 Google 会话、首次授权、取消、退出再登录、跨提供方隔离和 GitHub 历史回读。
