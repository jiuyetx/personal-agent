# iOS 的 Google 和 GitHub 登录

iOS 用 URLSession 直接调用 Go 后端 Webchat 的 HTTPS API。Cloudflare Worker 将 API 请求转到源站，网页前端不参与聊天和会话校验。登录、历史记录、连接器和设备工具都由这个后端处理。

Google 登录只请求 `openid`，不会获取用户的邮箱、通讯录或日历。访问 [Gmail 和 Google 日历](ios-connectors.md) 仍要单独连接。Google 和 GitHub 账号相互独立。查看历史对话时，请使用原来的登录方式。

## 先确认 iOS 连接的服务

在仓库根目录执行 `cp -n ios/Config/Local.example.xcconfig ios/Config/Local.xcconfig`，把 `AGENT_HOST` 改为实际主机名，例如 `chat.example.com`。对应的服务端 `WEBCHAT_ORIGIN` 为 `https://chat.example.com`，末尾不带斜杠。重新构建后在应用「设置 → 云端服务」核对域名。每个新工作树都需要自己的本机配置，Git 不会同步这个文件。

点击「使用 Google 登录」后，按钮显示进度。应用先向 Webchat 请求授权地址，验证通过后才打开系统浏览器。若提示「当前服务器尚未启用」，可以取消或主动选择 GitHub 登录。点击「使用 GitHub 登录」会在临时网页窗口中打开 GitHub 授权页。

## 服务配置

下表中的域名应与 `WEBCHAT_ORIGIN` 和 iOS 的 `AGENT_HOST` 一致。只在服务端配置密钥，禁止把真实值写入源码、日志或应用包。Webchat 启动需要 GitHub 的两项配置。缺少任一 Google 登录变量时，Google 登录初始化会返回 501。

| 服务 | Webchat 环境变量 | 注册的 HTTPS 回调 |
| --- | --- | --- |
| [Google Web OAuth](https://developers.google.com/identity/openid-connect/openid-connect) | `WEBCHAT_GOOGLE_LOGIN_CLIENT_ID`、`WEBCHAT_GOOGLE_LOGIN_CLIENT_SECRET` | `https://<主机>/auth/google/login/callback` |
| [GitHub OAuth App](https://github.com/settings/developers) | `WEBCHAT_GITHUB_ID`、`WEBCHAT_GITHUB_SECRET` | `https://<主机>/auth/github/callback` |

### Google

1. 在 [Google Auth Platform](https://console.cloud.google.com/auth/overview) 选择项目，配置品牌和受众。外部应用处于测试阶段时，把验收用的 Google 账号加入测试用户。
2. 在「客户端」创建类型为「Web 应用」的 OAuth 客户端。把表中的 Google HTTPS 回调完整填入「已获授权的重定向 URI」。登录仅请求 `openid`，无需开通 Gmail 或日历权限。
3. 将这个客户端的 ID 和密钥分别写入表中的两项登录变量。连接器使用独立的 `WEBCHAT_GOOGLE_CLIENT_ID` 和授权回调。浏览器能否直接选账号取决于已有登录状态和 Google 的验证要求。

### GitHub

沿用 Webchat 的 GitHub OAuth App。在 GitHub 的 Developer settings → OAuth Apps 中核对 Authorization callback URL 与表中的地址一致。iOS 打开 `/auth/github`，授权完成后只保存经过 `/v1/session` 验证的 Webchat 会话。

### 加载与检查

- 通过现有的服务端密钥管理方式为 `webchat.service` 注入变量。修改后重启 Webchat 使其生效。域名未变时，无需为服务端密钥更新重新构建 iOS。
- 沿用 `WEBCHAT_DATA_KEY`。使用已有 Webchat 发布流程在启动前应用全部内嵌迁移，包括 `005_social_identities.sql` 和 `006_sessions.sql`。身份表仅保存提供方和稳定用户标识的带密钥摘要及其内部用户编号，强制逐行隔离。更换数据密钥会影响身份映射和已有数据解密。
- 同步实际承载域名的 Cloudflare Worker，保持手动处理重定向、禁止缓存、保留 `Set-Cookie`。禁止记录认证头、请求体、回调查询串和回跳地址。正在进行的 Google 授权和一次性票据仍保存在进程内，遇到重启请重新发起授权。

### 会话恢复与发布验收

首次从内存版升级时，旧会话无法迁移，用户需重新登录一次。以后只要沿用同一个 Webchat 数据库、`WEBCHAT_DATA_KEY` 和 `WEBCHAT_ORIGIN`，重新发布后仍可使用未过期的会话。会话自登录起有效 12 小时，重启和验证都不会续期。退出登录会撤销当前会话。

iOS 把验证过的 Cookie 存在钥匙串里。服务端的 `webchat.sessions` 表只保存带密钥的 Cookie 摘要、用户编号和到期时间。应用启动或回到前台时，如果尚未恢复登录，会用已有 Cookie 请求 `GET /v1/session`。遇到 502、503、504 或部分连接故障时，应用分别等待 1 秒、2 秒后重试，最多重试两次。短暂故障会保留钥匙串记录，恢复后也可点「重新验证已有登录」。401 表示会话无效，需要重新登录。应用不会自动重发聊天消息或重复兑换授权票据。

验收时先登录并打开历史记录，再重新发布 Webchat。在 12 小时内重新打开应用，确认可直接查看同一账号的历史。退出后再重启服务，确认原会话无法恢复。

### 检查登录配置

在仓库根目录运行以下检查。它从本机配置读取主机名，只输出初始化状态码，不跟随跳转，不使用账号、不保存返回的授权地址。

```sh
host=$(awk -F= '/^[[:space:]]*AGENT_HOST[[:space:]]*=/ {gsub(/[[:space:]]/, "", $2); print $2}' ios/Config/Local.xcconfig)
origin="https://${host:?请先配置 AGENT_HOST}"
challenge=$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=')
curl --max-time 15 -sS -o /dev/null -w 'Google HTTP %{http_code}\n' \
  -H "Origin: $origin" -H 'Content-Type: application/json' \
  --data "{\"provider\":\"google\",\"challenge\":\"$challenge\"}" \
  "$origin/v1/auth/start"
curl --max-time 15 -sS -o /dev/null -w 'GitHub HTTP %{http_code}\n' "$origin/auth/github"
```

| 结果 | 下一步 |
| --- | --- |
| GitHub 302 | 服务已生成 GitHub 授权跳转，继续在应用内检查登录表单。 |
| Google 200 | 服务已生成授权地址。还需用测试账号完成回调和会话验证，确认密钥有效。 |
| Google 501 | 检查 Google 登录的两个变量是否均已加载到正在运行的 Webchat 进程。重新安装 iOS 无法启用服务端登录。 |
| 403 | 核对请求的 `Origin` 与 `WEBCHAT_ORIGIN` 完全一致，并检查代理是否保留该请求头。 |
| 404、405 | 检查 Webchat 版本及 Cloudflare Worker 是否允许 `POST /v1/auth/start`。 |
| 000、超时 | 检查主机名、网络、证书和服务可达性。 |

## Google 授权流程与验收

1. 应用以 JSON 提交 `POST /v1/auth/start`，包含提供方和本机随机校验值的 SHA-256 摘要。系统浏览器访问授权页，流程有效期为十分钟。
2. Google 通过 `GET /auth/google/login/callback` 返回 Webchat。回调验证状态后跳转到 `personalagent-login://oauth/complete`，只带状态和最多两分钟有效的一次性票据，或取消、失败标记。
3. 应用通过 `POST /v1/auth/finish` 交回状态、票据和原校验值。两个 POST 接口都要求精确匹配的 `Origin`。后端交换授权码并验证身份令牌，再签发 Webchat 会话。应用使用 `GET /v1/session` 复核后才保存会话。
4. 本地运行 `bash deploy/check-webchat.sh` 和 `node --test web/test/worker.test.js`。测试使用独立的临时 PostgreSQL、模拟提供方和本地签发的测试令牌。上线后另用测试账号核对已有 Google 会话、首次授权、取消、退出再登录、跨提供方隔离和 GitHub 历史回读。
