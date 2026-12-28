# Agent 确认操作、邮件分类规则与长期目标（V1.3/V1.4）

V1.3 让 Agent 可以提议对外部服务做写操作，但每个提议都先进入统一的确认队列，由你在 iOS「待确认操作」或 REST 中批准后才真正执行。V1.4 在此基础上加入长期目标：目标由模型拆解成步骤，并由每周复盘任务跟踪进展。

## 确认操作队列（webchat.actions）

Agent 通过 `action_propose` 工具提交提议，支持四类：

| kind | 说明 | 载荷 |
|---|---|---|
| `gmail_send` | 新邮件 | 收件人、主题、正文、目标账号 |
| `gmail_reply` | 回复某封邮件 | 原邮件 ID、thread/references、收件人、正文 |
| `gmail_modify` | 归档/标星/已读等 | 消息 ID、动作 |
| `calendar_event` | 新建日程 | 标题、起止时间（RFC 3339）、账号 |

提议内容（收件人、正文、日程时间等）整体用应用层 AEAD 加密存入 `payload`，列表里只保留明文 `summary` 一行描述。状态机：`pending → executed / failed / cancelled`，`actionDecide` 用 `status='pending'` 条件更新保证批准与取消不会互相覆盖；执行中的临时故障（网络、Google 5xx）保持 pending 可再次批准，永久故障（参数无效、授权失效、4xx）落为 `failed` 并把原因写进加密的 `receipt`。

日程批准前会重新查询主日历做冲突检测：与已有事件时间重叠时返回 HTTP 409 和冲突列表，操作保持 pending；客户端展示冲突后可带 `force` 再次批准，force 会写回密文载荷防止重复确认。

REST：

- `GET /v1/actions` — 最近 50 条，含已开封的执行回执
- `POST /v1/actions/{id}` — `{"action":"approve"|"cancel","force":bool}`；409 时 body 为 `{"error":"conflict","conflicts":[...]}`

## 邮件分类规则（webchat.mail_rules）

`mail_rules` 保存用户对启发式分类的纠偏：`sender` 规则按解析后的 From 地址精确匹配，`keyword` 规则对主题/发件人/摘要做大小写不敏感的子串匹配；同一封邮件命中多条时**最后创建的规则生效**。规则在 `Classify` 之后、日报 promotion 判断之前应用，因此能覆盖自动分类。

REST：

- `GET /v1/mail-rules`、`POST /v1/mail-rules`（`match`/`value`/`category`）、`DELETE /v1/mail-rules/{id}`
- 分类取值与日报分组一致：求职/工作/财务/出行/安全/个人/资讯/社交/论坛/推广/其他

## 长期目标（webchat.goals）

`goals` 存目标标题、状态、目标日期等元数据，详情文本、拆解步骤、复盘任务关联和进展笔记整体加密在 `payload` 里。状态：`active / paused / done / archived`；步骤状态：`pending / done / skipped`。

- `POST /v1/goals` 创建时可带 `plan:true`，服务端用一次无工具的模型调用把目标拆成不超过 12 个步骤（标题 ≤200 字符，`due` 仅在可推断时给出）。
- 每个 active 目标自动创建一条 `@weekly sun 20:00`（北京时间）的 prompt 类型定时任务，投递到以 goal id 命名的会话；提示词要求模型用 `goal_list`/`goal_update` 工具核对步骤、标记完成、写进展笔记，且不重复提醒已 done/skipped 的步骤。目标 done/archived 时复盘任务一并取消，resume/reopen 时重建。
- `POST /v1/goals/{id}` 支持 `action`（pause/resume/done/archive/reopen）、`step_id`+`step_status` 更新单个步骤、`note` 覆盖进展总结；`GET /v1/goals[/{id}]` 返回解密后的完整视图。

Agent 侧工具：`goal_list`（只读）和 `goal_update`（步骤状态/目标状态/进展笔记），聊天轮次与周复盘任务都可用。

## iOS

- 「菜单 → 待确认操作」：`ActionsView` 列出提议，批准/拒绝；日程冲突时弹出冲突事件列表并提供「仍然创建」（force）。
- 「菜单 → 长期目标」：`GoalsView` 列表 + 新建（可选模型拆解、目标日期）+ 详情页逐步骤勾选。
- 「菜单 → 邮件分类规则」：`MailRulesView` 管理 sender/keyword 规则；Gmail 邮件详情右上角「纠正分类」可从当前邮件一键生成规则。
- 「今日」页新增「待确认的 Agent 操作」入口。

边缘 Worker 已放行 `/v1/actions*`、`/v1/mail-rules*`、`/v1/goals*`。
