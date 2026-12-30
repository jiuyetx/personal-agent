# Personal Agent for iOS

打开应用直接进入对话。在输入框写好问题，发送时再登录。应用使用 Swift 6、SwiftUI、MVVM、URLSession 和 SSE，无第三方运行时依赖。

<img src="docs/home.png" width="245" alt="云端对话首页"> <img src="docs/login.png" width="245" alt="Google 和 GitHub 登录选项"> <img src="docs/connectors.png" width="245" alt="连接器中心">

## 对话与历史

- 上滑自动加载同一账号的历史。输入框的加号里可以搜索消息并定位原文，也可以导入资料。各设备都从同一条时间线读取普通聊天、定时交付、邮件日报、后台报告和审批记录。
- 旧消息沿用会话最后活动日期及会话内部顺序。新版消息记录自己的发送时间。App 缓存最近 30 条记录，缓存跟随本次登录，退出后清除。
- 需要做决定时，回复气泡底部会出现几条可直接发送的回复。点一下就会以你的身份发送选中的原话，原位置保留勾选和其他方案，输入框里的草稿也会保留。点「…」可以多选、换一批或跳过，也能回复「第二个」「前三个都做」。发邮件和改日程仍按现有流程预览并确认。
- 可以在对话中直接委托定时提醒、Gmail 日报和后台报告。卡片随任务状态更新，点开可以看来源、审批或重试。
- Bark 待确认通知可选。服务端须同时配置设备密钥与 `WEBCHAT_BARK_OWNER_ID`。点击通知可打开审批详情。

## 主动跟进

明确委托和已确定日期的个人重要事项可由 Agent 在对话中建立后台任务。任务的进度、报告与跟进选项都在聊天里。可在「设置 → 主动跟进与通知」按账号启用后台邮箱或日历检查，并单独开启推送。详见[对话任务与主动跟进](../docs/conversation-followups.md)。

## 记忆、连接与资料

- 在菜单中打开「记忆与隐私」，可添加、查看、更正或删除个人资料、偏好及进展记录。对话中也支持「记住我希望先看结论」「记住目前在等审批」「忘记那条汇报偏好」「继续上次的报告」。记忆随云端账号保存，可回看仍存在的来源对话。
- 连接授权过期时，可在对话或任务详情的按钮中恢复连接。Gmail 日报恢复时需重新确认每天读取邮箱的授权。已经产生过变更的对话不会自动重发。
- 「资料库」可搜索对话正文、目标、定时任务、工作流及资料。支持导入 24 KiB 以内的 UTF-8 TXT/Markdown，也可长按对话回复或从报告中保存资料。
- 输入框的麦克风使用设备支持的本机听写，结果留在草稿中。Siri 和快捷指令可运行「打开 Agent 对话」，打开后仍由用户发送内容。
- 添加「Personal Agent 今日」小组件后，在 App 的通知与隐私设置中开启数量显示。小组件只缓存当天待确认和新交付的数量，退出账号或关闭开关会清除快照。真机签名时，需要给 App 与小组件启用 App Group `group.com.jiuyetx.PersonalAgent`。

## 运行

使用 Xcode 26 或更高版本，部署目标为 iOS 17。打开 `PersonalAgent.xcodeproj`，选择共享方案 `PersonalAgent` 和一台 iPhone 模拟器，按 ⌘R。真机安装需要在 Signing & Capabilities 中选定自己的开发团队，并按需修改应用标识符。

iOS 直接调用 Go 后端 Webchat 的 HTTPS API，聊天请求不经过网页前端。首次克隆后，如需登录，请在仓库的 `ios/` 目录创建本机配置。密钥只在服务端配置，详见[登录接入](../docs/ios-login.md)和[发布说明](../docs/ci.md)。

```sh
cp -n Config/Local.example.xcconfig Config/Local.xcconfig
```

把 `Config/Local.xcconfig` 中的 `AGENT_HOST` 替换为实际域名，只填主机名，省略协议、端口和路径。重新构建后，点右上角「登录」。未配置服务时仍可使用设备连接器。Google 登录需要后端及边缘路由配套更新，具体见下方「登录配置」。

本机配置已被 Git 忽略。域名会写入应用的 Info.plist，可在「设置」里查看。请勿把令牌、OAuth 密钥、数据库连接串或个人网关凭据放进工程和安装包。

## 功能和数据边界

| 入口 | 处理与存储 |
| --- | --- |
| 云端对话 | 首页示例填入草稿，对话气泡内的建议点选即发。未登录时点发送会打开登录页，草稿只保留在当前窗口。登录成功后仍需主动发送。支持流式回复和停止。 |
| 聊天历史 | 上滑浏览，输入框旁的加号可打开搜索和资料。退出登录后清除本机缓存，云端历史保留。 |
| 登录身份 | Google 和 GitHub 各自对应独立账号，不按邮箱合并。访问原 GitHub 对话时请沿用 GitHub 登录。登录不授权邮箱或日历。 |
| 系统操作 | [App Intents](https://developer.apple.com/documentation/appintents/) 保留「在本机整理文本」，通过 [Foundation Models](https://developer.apple.com/foundation-models-framework/) 提取摘要和待办，要求本机身份验证。 |

已移除本机对话、随手记和新建笔记的快捷操作。升级后应用不再打开旧 SwiftData 笔记库，也不会主动删除或上传旧笔记。

## 连接器

点输入框左侧的拼图图标，或从左上角菜单进入「连接器」。可以搜索中英文名称，在「可连接」与「已连接」之间切换。下拉可刷新连接状态。

| 连接器 | 可执行的操作 | 授权与数据范围 |
| --- | --- | --- |
| Gmail | 添加、切换或断开多个账号。按收件箱、未读、重要、星标、已发送筛选，支持 Gmail 搜索语法和分页。管理模式可更改星标和已读状态、归档或移回收件箱、写信和回复。 | 按账号选择只读或管理权限。正文为纯文本节选，不加载远程图片和附件。每次发送需先预览并明确确认，结果不明时请到已发送中核实。 |
| Google 日历 | 查看主日历从今天起七天内的活动，含全天活动。管理模式可以新建带起止时间的活动。 | 单独授权，可与 Gmail 使用不同账号。当前只操作主日历，不邀请其他人。 |
| 系统日历 | 浏览从今天起七天的活动，新建到系统默认日历。 | [EventKit](https://developer.apple.com/documentation/eventkit/accessing-the-event-store) 日历完整访问。 |
| 提醒事项 | 查看未完成列表、添加带时间和闹钟的提醒、确认完成。连接后还可从 Gmail 详情带入邮件标题，编辑并确认后保存。 | EventKit 提醒事项完整访问。新提醒写入系统默认列表。 |
| 健康 | 查看今天的步数、步行和跑步距离、活动能量和锻炼时间。 | 仅请求 [HealthKit 读取权限](https://developer.apple.com/documentation/healthkit/authorizing-access-to-health-data)。用户可按指标选择。无记录或未授权的指标显示「暂无数据」，不会推断为零。 |

**设备权限**　系统日历、提醒事项和健康无需登录。选中连接器后，再点连接才会请求系统授权。连接器详情在本机显示数据。系统日历与提醒事项的同步由对应的系统账户设置决定。断开会停止本应用访问，系统权限可在系统设置或「健康」App 中单独管理。真机签名时需要为应用标识符启用 HealthKit，并使用包含对应权限的描述文件。

**在对话里查步数**　先在「连接器 → 已连接 → 健康」确认今天有步数记录。登录后问「我今天走了多少步」，App 会显示本次要发送的步数。点击「仅本次发送」后，云端模型才能读取这个数值。选择「不发送」或确认超时都不会发送数值。授权只适用于当前问题，回复会保存在云端对话历史中。无需连接 Google 服务。

**Google 账号**　先登录 Personal Agent，再通过系统浏览器选择 Google 账号。服务端需启用 Webchat 的 Google 连接器和 Cloudflare 路由。Google Web 客户端和密钥仅配置在服务端，Google 回调为 `https://<AGENT_HOST>/auth/google/connectors/callback`。iOS 通过 `personalagent-connectors://oauth/complete` 接收一次性票据，交给原登录会话完成绑定。Google 令牌保存在 Webchat 的加密存储中。已登录的用户可以在连接器详情点击「断开账号」删除对应凭据。要在 Google 撤销授权，请到 [Google 账号连接管理](https://myaccount.google.com/connections)，这可能同时影响同一账号的其他 Google 连接。

**邮件分类与提醒**　从「连接器 → 已连接 → Gmail」选择邮箱。只读授权即可在列表和详情看到优先级、分类。分类来自 Gmail 系统标签、发件人、主题和预览的规则匹配，可能误判。分类筛选和「只看高优先级」作用于已加载的邮件，点「加载更多」可扩大范围。「重要」仍按 Gmail 标记筛选。分类不会改写邮箱标签。

在每个需要提醒的账号中打开「重要未读邮件提醒」，允许系统通知。首次仅记录当前位置。新到的收件箱邮件在检查时仍未读、优先级高且未被 Gmail 标记为推广，才会触发本地通知。点通知可打开对应邮件。退出登录或断开账号会关闭相关提醒，重新登录需重新开启。

应用在前台时自动检查，即使当前停在对话页也能收到提醒。后台依赖系统安排的 App 刷新，锁屏、强制退出或后台刷新受限时可能收不到及时提醒，重新打开后会补查。Gmail 本地提醒与「主动跟进与通知」中的原生推送可分别开启。使用前需同步部署新版 Webchat 服务和边缘 Worker，详见[连接器协议及验收步骤](../docs/ios-connectors.md#gmail-分类与本地提醒)。

**邮件日报**　在「连接器 → 已连接 → Gmail → 选择邮箱」打开「每日自动分类与总结」。从下一个北京时间 08:30 起，服务器每天汇总过去 24 小时的收件箱邮件。日报包含分类统计和基于主题与预览生成的重点摘要，在聊天时间线或邮箱的「打开最近一期日报」查看。关闭 App 或退出登录后仍会执行，不额外推送。关闭开关、断开或重新授权会停止此邮箱的日报。详见[服务端配置和数据范围](../docs/ios-connectors.md#gmail-每日自动分类与总结)。

**本机邮件摘要**　支持本机模型的设备可手动汇总当前账号在本地当天收到的最近 15 封收件箱邮件，输入限于发件人、主题和预览。单封邮件可以从正文节选中提取要点和待办。手动摘要在本机运行。本地只为已开启的邮件提醒保存同步位置和近期去重 ID，不保存邮件正文。

## 登录配置

Google 登录通过 [ASWebAuthenticationSession](https://developer.apple.com/documentation/authenticationservices/authenticating-a-user-through-a-web-service) 打开官方授权页。系统浏览器可以复用已有登录状态，应用不会要求每次重新输入密码。只在 Gmail 或系统邮件中添加过 Google 账号时，浏览器可能仍要求登录。账号选择、二次验证和授权提示由对应服务控制。

使用 Webchat 的 HTTPS 域名注册下表中的回调。环境变量只写入 Webchat 服务端。Google 登录使用 Web 应用客户端，和连接器分开配置。GitHub 登录沿用 Webchat 的 OAuth App。

| 登录方式 | 服务端变量 | 服务端回调 |
| --- | --- | --- |
| Google | `WEBCHAT_GOOGLE_LOGIN_CLIENT_ID`、`WEBCHAT_GOOGLE_LOGIN_CLIENT_SECRET` | `https://<AGENT_HOST>/auth/google/login/callback` |
| GitHub | `WEBCHAT_GITHUB_ID`、`WEBCHAT_GITHUB_SECRET` | `https://<AGENT_HOST>/auth/github/callback` |

启用前需在独立的 Webchat 库应用全部内嵌迁移，包括 `005_social_identities.sql` 和 `006_sessions.sql`，沿用既有数据密钥，并更新 Webchat 与实际提供该域名的 Cloudflare Worker。保留原有 GitHub 配置。

点击「使用 Google 登录」后，按钮会显示登录进度。系统授权页只在 Webchat 返回有效地址后打开。看到「云端服务未配置」时，检查当前工作树的 `Config/Local.xcconfig` 并重新构建。弹窗提示 Google 登录尚未启用时，可以取消或选择 GitHub 登录。服务端接入步骤、状态检查命令及排查表见[登录接入说明](../docs/ios-login.md)。

## 云端协议

Google 登录仅请求 `openid` 身份权限。服务端通过 `personalagent-login://oauth/complete` 回传状态和一次性票据，应用再用发起登录时生成的随机校验值换取 Webchat 会话。GitHub 沿用临时 WKWebView。所有登录方式都通过 `/v1/session` 验证服务端 Cookie，成功后存入按服务隔离的本机钥匙串。注销时清除本地凭据并请求服务端撤销会话。Webchat 会话保存在独立的 PostgreSQL 库，有效期为 12 小时。首次从内存版升级时需要重新登录一次，此后的重新部署会保留有效会话。短暂断线时应用会重试会话验证，详见[会话恢复与发布验收](../docs/ios-login.md#会话恢复与发布验收)。

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| POST | `/v1/auth/start`、`/v1/auth/finish` | 发起 Google 登录、兑换一次性票据 |
| GET | `/auth/google/login/callback` | Google 身份回调 |
| GET | `/auth/github`、`/auth/github/callback` | GitHub 网页授权与回调 |
| GET | `/v1/session` | 验证 Cookie，取得非凭据的会话标签 |
| GET | `/v1/conversations` | 最近 100 条对话 |
| GET | `/v1/conversations/{id}?before={revision}` | 每页最多 20 轮，第一页省略 before |
| GET | `/v1/timeline` | 时间线，支持 before、after、anchor、revision，以及 q 分页搜索 |
| POST | `/v1/timeline` | 跳过指定轮次的建议 |
| POST | `/v1/chat` | iOS 发送 timeline=true，选择建议时附上 choice。旧客户端仍可以 conversation_id 续聊 |
| POST | `/auth/logout` | 撤销当前会话 |
| GET | `/v1/connectors/accounts` | 列出当前用户的连接 |
| POST | `/v1/connectors/{connect,finish,disconnect}` | 请求授权、完成绑定、断开账号 |
| POST | `/v1/connectors/{list,get,modify,prepare,send}` | 邮件检索、详情、改标记、预览和发送 |
| POST | `/v1/connectors/digest` | 查询、开启或关闭当前 Gmail 账号的服务端日报 |
| POST | `/v1/connectors/alerts` | 建立 Gmail 同步位置、前台长轮询与后台增量检查 |
| POST | `/v1/connectors/{events,createEvent}` | Google 主日历的查询和新建 |
| POST | `/v1/device/tool-result` | 回传设备工具在本机执行的结果 |

URLSession 关闭自动 Cookie 存储、URL 缓存和重定向。已验证请求绑定 `X-Webchat-Session`，写操作携带精确的 `Origin`。问题最多 8192 个 UTF-8 字节，JSON 请求体最多 32 KiB。SSE 按 `meta → 可选的 status → delta → done` 处理，校验对话 ID、Trace ID 和轮次。收到 `error` 或提前断流时保留草稿，不自动重发。停止后可从历史记录核对是否已提交。

每条 `status` 只含 `stage`、固定中文 `label` 和 `step`。每个请求从 `received` 的第 1 步开始，正文前每次实际调用模型（`thinking`）、执行工具（`tool`）以及首次准备输出（`answering`）各加 1。心跳和正文片段不计步。iOS 和 Web 只在看到连续的下一步后，才将上一步放入最近三步的摘要，工具执行结束不保证业务操作成功。旧服务端未提供进度时只显示等待时间和通用提示。首段非空白正文抵达或请求结束后，进度随即清除，不写入历史。

聊天请求带 `X-Webchat-Device: ios` 以启用设备工具。服务端 Agent 需要设备数据时会在 SSE 中发出 `device_request` 事件（`request_id`、`tool`），应用在本机执行后通过 `/v1/device/tool-result` 回传文本，模型再继续生成回复。支持的工具为 `device_activity`（今日健康指标）、`device_events`（未来七天系统日程）和 `device_reminders`（未完成提醒），均只读且要求对应连接器已启用。日程和提醒事项按需发送给云端模型，健康数值须先在本机确认。工具结果不单独存入连接器库，回答中引用的内容会随对话保存。

排查设备问题时，确认 Webchat 和 Mac 上的 `webchat-model` 都已更新并启用工具。遇到步数等设备问题，iOS 流式请求应走主模型的 `tools.loop`。跟踪记录中的 `device.roundtrip` 只表示设备请求是否收到回应，无法据此判断具体权限或数值。

服务端另有四个 Google 只读工具（`google_accounts`、`gmail_search`、`gmail_read`、`google_calendar`），复用已保存的连接令牌，网页端同样可用。它们只读取邮件列表/正文和日程，不执行发送、改标记或新建等写操作。

## 测试

在 `ios/` 目录使用完整 Xcode 的命令行工具。运行 `bash ../.github/ci/ios.sh` 可在本地执行 Swift 测试、模拟器测试和未签名构建，并自动清理一次性模拟器。GitHub Actions 不运行这些检查。也可以分步执行，下面的命令只在当前终端会话选择 Xcode，模拟器名称可按本机安装情况替换。

```sh
export DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer
swift test
xcodebuild test -project PersonalAgent.xcodeproj -scheme PersonalAgent \
  -destination 'platform=iOS Simulator,name=iPhone 17' -parallel-testing-enabled NO
xcodebuild build -project PersonalAgent.xcodeproj -scheme PersonalAgent \
  -configuration Release -destination 'generic/platform=iOS' CODE_SIGNING_ALLOWED=NO
```

`Package.swift` 单独运行网络协议测试。Xcode 测试还覆盖钥匙串、对话状态、授权和界面。界面测试通过 Debug 参数 `-SkipSessionRestore` 跳过已有登录，使用 `-NoCloudService` 在模拟器上验证缺少域名时的点击反馈。默认使用合成数据。

以下两项可选检查会访问已配置的服务，不会填写凭据或发送消息。按需在上面的模拟器测试命令末尾追加一项。

- `'SWIFT_ACTIVE_COMPILATION_CONDITIONS=$(inherited) DEBUG CHECK_LOGIN_PAGE'` 检查 GitHub 登录表单。
- `'SWIFT_ACTIVE_COMPILATION_CONDITIONS=$(inherited) DEBUG CHECK_DISABLED_SOCIAL_LOGIN'` 仅用于 Google 登录返回 501 的环境，检查错误弹窗和切换到 GitHub 登录的流程。

连接器测试覆盖多账号、会话请求、授权回调、日历时区、摘要输入范围、邮件分类、通知去重与失败重试、搜索和授权前状态。可在一次性模拟器上额外运行 `testDeviceConnectorRoundTrip`。仅在该模拟器上预先给测试应用授予 calendar 和 reminders 权限，再在测试命令附加 `'SWIFT_ACTIVE_COMPILATION_CONDITIONS=$(inherited) DEBUG CONNECTOR_SIMULATOR_QA'`。该用例会在模拟器里新建日程和提醒，验证回读、完成提醒并断开。普通测试不执行这些写入。

真机验收还需检查 Google 和 GitHub 回调，分别测试浏览器已登录和未登录 Google 的情况，确认取消不会发送草稿。再检查 HealthKit 分项授权、实际流式回复、Apple 智能推理、Siri 和快捷指令调用。设备端模型可用性取决于设备、系统和 Apple 智能设置。

## 目录

- `App/Connectors` 包含连接器中心、Google 授权与业务页面、EventKit 和 HealthKit。
- `App/Cloud` 包含 Webchat 请求、SSE 解析和钥匙串存储。
- `App/ViewModels` 管理登录和对话状态，`App/Views` 包含 SwiftUI 页面与临时登录页。
- `App/Intelligence` 包含设备端结构化摘要和系统快捷操作。
- 应用标志和 GitHub 登录图标沿用 Personal Agent 网页端的现有资源。[Google 登录图标](https://www.gstatic.com/images/branding/product/2x/googleg_48dp.png)来自 Google。
- [Gmail 图标](https://www.gstatic.com/images/branding/product/2x/gmail_2020q4_48dp.png)和 [Google 日历图标](https://www.gstatic.com/images/branding/product/2x/calendar_2020q4_48dp.png)来自 Google 产品资源，用于在连接器中标识相应服务。
