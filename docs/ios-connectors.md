# iOS Google 连接器

Webchat 用户可以分别连接 Gmail 和 Google 日历。每个用户最多有 24 条连接，同一邮箱的两种服务各占一条。用相同服务和邮箱重新授权会替换原连接。个人 CLI 和微信的 Google 配置、数据库和令牌不会被 Webchat 访问。

iPhone 的系统日历、提醒事项和健康独立于 Google 服务。连接器详情只在本机展示数据。聊天时 iOS 通过 `X-Webchat-Device: ios` 声明支持设备工具，服务端 Agent 按需发出 `device_request` SSE 事件，应用执行后经 `POST /v1/device/tool-result` 回传文本供模型使用。健康数值需用户在本机预览并确认后才会发送。回复中引用的数据会随对话历史保存。详见 [iOS 设备权限和使用说明](../ios/README.md#连接器)。

聊天 Agent 还内置四个 Google 只读工具（`google_accounts`、`gmail_search`、`gmail_read`、`google_calendar`），直接复用已加密保存的连接令牌，网页端和 iOS 端均可用。多账号时工具返回候选邮箱和连接 ID，由模型在参数中指定 `account`；令牌过期时返回提示用户重新连接的错误文本。发送邮件、修改标签和新建日程仍只走连接器页面的确认流程，不暴露给 Agent。

## 准备服务

1. 在 Google Cloud 项目中启用 Gmail API 和 Google Calendar API。配置 OAuth 同意屏幕，测试期添加测试用户。新建 [Web 应用 OAuth 客户端](https://developers.google.com/identity/protocols/oauth2/web-server)，或复用 [iOS 登录](ios-login.md)使用的 Web 客户端。添加已授权的重定向地址 `https://<Webchat 主机>/auth/google/connectors/callback`，主机需与 `WEBCHAT_ORIGIN` 一致。复用时保留原来的 `/auth/google/login/callback`，两个地址都要登记。不要填写 iOS 回跳地址或 CLI 的回环地址。
2. 只在 Webchat 服务的受保护环境中设置 `WEBCHAT_GOOGLE_CLIENT_ID` 和 `WEBCHAT_GOOGLE_CLIENT_SECRET`。两个值都留空时连接器返回 501，缺少其中之一会使服务拒绝启动。沿用原来的 `WEBCHAT_DATA_KEY`，不要把真实值保存到源码、日志或 iOS 包。
3. 发布新版 Webchat 前，用已有的独立 Webchat 数据库管理流程应用内嵌迁移。命令形式为 `webchat migrate --db pa_webchat --socket /var/run/postgresql --port <集群端口>`，要求 postgres 身份和本地套接字。发布接收器从服务配置读取集群端口，未指定时使用 5432。迁移 004 只在 Webchat 库创建 `webchat.google_connections` 和强制行级隔离策略。新版程序启动时还会检查迁移 005、006 的[登录身份表和会话表](ios-login.md)以及迁移 007 的邮件日报表和行级隔离。即使 Google 配置留空也应先迁移。原有应用角色没有建表权限。
4. 路由和请求方法白名单统一维护在 [web/edge/worker.js](../web/edge/worker.js)，发布流程见 [CI 与发布](ci.md)。保留手动重定向和禁止缓存，禁止记录回调查询字符串、认证头、请求体和响应体。Webchat 要能通过 HTTPS 访问 Google OAuth、用户信息、Gmail 和 Calendar API。
5. 使用单独的测试账号验收。重新启动会清除进行中的授权流程和发信预览。有效的 Webchat 会话和已有 Google 连接保存在数据库，重启后仍可使用。当前实现适合单实例，授权和确认步骤需在同一进程内完成。

如需暂停功能，移除两个 Google 环境变量后重启服务，并关闭对应边缘路由。此操作不会删除已有授权记录。计划撤销访问时应先让用户断开连接，或在 [Google 账号](https://myaccount.google.com/connections) 撤销授权。

## 点击连接后未出现 Google 授权页

- 先确认应用「设置 → 云端服务」中的主机。用不带查询参数的 GET 请求访问该主机的 `/auth/google/connectors/callback`。返回 501 表示连接器未启用，检查上述两项连接器环境变量并重启服务。即使复用了同一客户端，后端也不会自动读取 `WEBCHAT_GOOGLE_LOGIN_*` 作为连接器配置。
- 此检查返回 403 表示连接器已启用并拒绝了没有有效授权流程的回调。它只验证服务开关。若 Google 提示 `redirect_uri_mismatch`，检查实际使用的 Web 客户端是否登记了完整的 HTTPS 回调，特别注意主机、路径和末尾斜杠。
- 在 iOS 选择「连接只读账号」，确认系统授权页能打开。完成同意后应回到原连接器并显示邮箱。登录 Personal Agent 和访问 Gmail 仍需分别授权。

## 权限与网络协议

每次连接只申请 `userinfo.email` 和下表中的一个作用域。表中省略共同前缀 `https://www.googleapis.com/auth/`。上线前核对 [Gmail 权限与验证要求](https://developers.google.com/workspace/gmail/api/auth/scopes)和 [Calendar 权限](https://developers.google.com/workspace/calendar/api/auth)。

| 服务 | 只读 | 管理 | 应用开放的写操作 |
| --- | --- | --- | --- |
| gmail | gmail.readonly | gmail.modify | 星标、已读、归档及反向操作，确认后发送单收件人纯文本和回复 |
| calendar | calendar.events.owned.readonly | calendar.events.owned | 在主日历新建有起止时间的活动，不添加参与者 |

所有 `/v1/connectors/` 操作需要 Webchat 会话 Cookie 和对应 `X-Webchat-Session`。POST 还需精确匹配的 `Origin` 和 JSON 请求体，最大 32 KiB。调用者身份来自有效会话。业务请求的 `account` 为服务端返回的连接 ID。

| 方法和路径 | 行为 |
| --- | --- |
| GET accounts | 返回 ID、类型、邮箱、模式，无令牌 |
| POST connect | 传 kind 和 mode，返回 Google 系统浏览器授权 URL 和 flow。启用 PKCE，十分钟有效 |
| GET /auth/google/connectors/callback | 唯一使用完整路径的外部回调。核对 state 后向 iOS 自定义协议传一次性 ticket，不传 Google code 或 token |
| POST finish | 由发起会话提交 flow 和 ticket。交换授权码，检查 scope 和已验证的邮箱，完成加密存储 |
| POST disconnect | 按用户和连接删除凭据。iOS 默认不要求 Google 全局撤销，避免影响同一账号的其他服务 |
| POST list、get、modify | 按 query 和 page 分页，每次最多 15 封。详情和修改指定 id，修改限定 action 白名单 |
| POST alerts | Gmail 只读增量检查。首次请求仅需 account，后续带 cursor。前台传 action=watch，后台省略或传空值。返回 cursor、ids 和 reset |
| POST digest | 传 Gmail 连接的 account 和 action（status、on、off）。返回 enabled，开启时还返回下一期截止时间 cutoff（Unix 秒）、最近仍可打开的日报对话 ID latest（如有）和异常状态 problem（如有） |
| POST prepare、send | 预览绑定账号的当前授权、登录会话和正文。五分钟内用一次性 ticket 确认，发送前即消费，失败不重试 |
| POST events、createEvent | 传 RFC 3339 格式的 start、end。查询支持 page，创建使用稳定的 32 位十六进制 id 和 subject，重复 ID 冲突时核查日历 |

服务器使用 Webchat 数据密钥加密账号和令牌，附加认证数据绑定用户与连接 ID。条件更新防止旧刷新覆盖断开后重新授权的连接。邮件正文和日程仅按请求经过后端，发信预览在内存中短暂保留，不加入对话、记忆或追踪。发信结果不明时必须先检查已发送邮件。授权过期返回 428，过期或已消费的预览返回 409。

## Gmail 每日自动分类与总结

先发布包含迁移 `007_mail_digests.sql` 的 Webchat 和允许 `POST /v1/connectors/digest` 的边缘 Worker，再更新 iOS。使用现有 Gmail 只读或管理授权即可，不增加 OAuth 权限。

在「连接器 → 已连接 → Gmail → 选择邮箱」打开「每日自动分类与总结」。每个邮箱默认关闭。首次从开启后的下一个北京时间 08:30 开始，之后每天运行。App 无需在线，退出登录后仍按账号运行。关闭开关、断开或重新授权会取消后续日报和未完成的进度。重新授权后需再次开启。已经生成的日报可以在历史记录里删除。

- 每期只统计前一天 08:30（含）到当天 08:30（不含）收到、检查时仍在收件箱内的邮件，包含已读和未读。分页查询，按邮件 ID 去重。沿用列表分类规则，不标记已读、不修改标签、不发送邮件。
- 每个邮箱每期生成一条「邮件日报」历史对话。可从邮箱页点「打开最近一期日报」，也可在登录后的历史记录里查看。没有邮件也会生成空收件箱说明。保留原有本地提醒，日报不发 Bark 或其他通知。
- 全部匹配邮件参与分类和数量统计。Webchat 模型最多接收优先级靠前的 24 封邮件的类别、优先级、主题和预览，安全类邮件替换为通用说明。不读取附件或完整正文，不调用聊天工具，不写入长期记忆。模型超时、不可用或预算不足时，保留分类统计和按优先级排列的摘录。
- Webchat 启动时和空闲时每 15 秒检查到期任务。先领取一个邮箱的一页，三分钟后可回收未完成的任务。分页进度加密保存，整期完成后清除。写入加密对话与推进下一期时间在同一事务内完成。重启后按原截止时间补跑。Gmail 临时错误五分钟后重试，授权失效时显示重新连接提示。邮箱页下拉可刷新状态。

验收时，给测试账号开启日报，关闭 App。到期后检查历史记录中的时间范围、分类、未读数和重点，并确认没有额外通知。使用下方隔离测试可模拟到期、跨页失败、重启续跑、撤销授权和多账号隔离，无需等待真实的 08:30。

## Gmail 分类与本地提醒

先部署 Go Webchat 及 Worker 的 `POST /v1/connectors/alerts` 路由，再安装 iOS 客户端。沿用 Gmail 只读或管理授权，无需额外数据库迁移、APNs 密钥或其他通知服务。旧版服务未返回分类时，iOS 仍可收发邮件。

- `list`、`get` 和 `modify` 的邮件记录新增 `category`、`priority`。分类器按 Gmail 标签和邮件元数据识别求职、财务、出行、安全、工作等类别。Gmail 重要标记和时效词可提升优先级，推广标签固定为低。Go 只调用只读接口做检查，不执行邮件内指令。启用聊天工具时，在 iOS 里问「最近有哪些高优先级未读邮件」，邮件搜索和读取工具也会返回分类与优先级。单次搜索最多 15 封，模型只能根据实际查到的结果回答。
- 开启时以邮箱当前 `historyId` 建立基线。前台长轮询立即查询一次，空闲时每隔 15 秒再查一次，最多再查三次。每次只查一页，按顺序处理最多 15 条变更记录，下一轮从最后处理的记录继续。请求结束后前台客户端重新连接，失败时退避。本地提醒依赖客户端请求，独立的邮件日报按服务端计划运行。参见 [Gmail 变更记录协议](https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.history/list)。
- 仅对 `messageAdded` 读取当前元数据，通知条件为收件箱、未读且高优先级。只返回匹配的邮件 ID，通知预览不含邮箱、主题或验证码。每个登录会话按邮箱分别保存游标和最近 128 个已通知 ID，部分投递失败时保留已投递 ID，整批成功后推进游标。Gmail 返回历史过期时重设基线并在邮箱显示补查提示，过期期间的历史需手动核对。
- 进入后台后由 [BGAppRefreshTask](https://developer.apple.com/documentation/backgroundtasks/bgapprefreshtask) 尝试每个已开启账号各检查一页，最早执行时间设为 15 分钟后。[实际执行由 iOS 调度](https://developer.apple.com/forums/thread/685525)。冷启动且锁屏时钥匙串可能不可用，保留原凭据保护并等待下次刷新。回到前台立即补查。

### 自研验收

1. 用测试邮箱开启提醒。确认旧邮件不触发通知，收件箱的分类切换和高优先级筛选可用。
2. 停在对话页，向测试邮箱投递一封主题为「面试邀请」的新邮件。预期只有一条通用通知，点开后进入对应邮件。另测已读、归档及推广邮件均不提醒。
3. 断网后恢复连接，确认补查和去重。关闭提醒、断开邮箱或退出登录后核对不再投递。后台调度和锁屏通知需在真机验证。

## 隔离验证

```sh
go test ./...
go vet ./...
bash deploy/check-webchat.sh
node --test web/test/worker.test.js
```

数据库脚本需要 PATH 上的 initdb 和 pg_ctl，在临时目录启动只监听 Unix 套接字的 PostgreSQL，重复执行迁移并运行竞态检测。Google 请求使用模拟传输层，覆盖多邮箱、权限隔离、跨会话回调、令牌刷新、预览重放、发送结果未知和日历请求。真实 Google 授权、外部邮件投递和线上路由需发布后单独验收。
