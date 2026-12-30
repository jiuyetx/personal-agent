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
- 系统为进行中的目标安排每周日北京时间 20:00 复盘。暂停目标会暂停复盘，完成或归档目标会取消复盘。恢复或重新打开目标时，系统会恢复或重新创建复盘任务。
- 每周复盘用 `goal_list` 核对已记录的步骤。后台的 `goal_update` 只允许更新与本次复盘任务绑定的进行中目标的进展笔记，不能替用户标记步骤完成或修改目标状态。
- `POST /v1/goals/{id}` 支持 `action`（pause/resume/done/archive/reopen）、`step_id`+`step_status` 更新单个步骤、`note` 覆盖进展总结；`GET /v1/goals[/{id}]` 返回解密后的完整视图。

用户在对话中明确委托目标时，Agent 可以通过 `goal_create` 创建并拆解目标，通过 `goal_list` 查看进展，通过 `goal_update` 更新步骤、目标状态和进展笔记。

## iOS

- 在聊天时间线打开待确认操作，查看详情并批准或拒绝。日程冲突时，先展示冲突事件，再由用户决定是否仍然创建。
- 在对话里委托长期目标。在资料库里搜索目标，打开详情即可更新步骤。
- 从 Gmail 管理邮件分类规则，也可以在邮件详情里纠正分类。

边缘 Worker 已放行 `/v1/actions*`、`/v1/mail-rules*`、`/v1/goals*`。
