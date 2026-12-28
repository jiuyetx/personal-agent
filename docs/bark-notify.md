# Bark 主动推送

Personal Agent 的后端主动推送由 **webchat 服务**直接投递到 iPhone 上的 Bark。推送只服务于登录 iOS App 的手机用户：微信/Telegram 只是对话入口，不产生也不转发推送事件。邮件提醒仍走 App 内本地通知，不重复。

## 架构

```
webchat (Oracle, 127.0.0.1:8788)                Bark → iPhone → Personal Agent App
  事件调用点 ──s.push()──▶ internal/bark ──POST /push──▶ api.day.app
  (notify.Notice + personalagent:// 深链)         device_key 仅存于此处
```

- `internal/notify`：`Notifier` 接口与 `Notice`/`Level` 契约（passive / active / timeSensitive / critical）。
- `internal/bark`：Bark 客户端，负责 payload 脱敏截断、4s 超时、有限重试和 event_id 去重。
- `internal/webchat/notify.go`：`server.push(level, eventID, convID, title, body)` 异步投递 helper。`convID` 非空时通知携带 `personalagent://conversation/<id>` 深链。

目前能力已就绪但**没有接事件调用点**——chat、task 等都是 App 的同步请求，真正需要主动触达的服务端事件出现时再挂 `s.push`。

## 深链

Bark 通知的 `url` 字段为 `personalagent://conversation/<conversation_id>`。iOS 端在 `Info.plist` 注册了 `personalagent` scheme，`HomeView` 通过 `.onOpenURL` 解析该路由并调用 `ChatViewModel.open(id)` 打开对应会话：

- 未登录时暂存目标，登录完成后自动打开；
- 正在生成回复时等本轮结束再打开；
- 打开时会关闭历史/登录等浮层。

会话 ID 为 32 位十六进制（与 `validID` / `Webchat.isID` 一致），非法 ID 的深链被忽略。

## 配置

仅 webchat 服务需要环境变量（systemd unit 追加 `Environment=` 或 `EnvironmentFile=`）：

```sh
WEBCHAT_BARK_DEVICE_KEY=<your-bark-device-key>   # Bark App 设备密钥，等同投递凭证
WEBCHAT_BARK_SERVER=https://api.day.app          # 可选，默认公共服务；自建填自有地址
WEBCHAT_BARK_GROUP=personal-agent                # 可选，手机上的通知分组
WEBCHAT_BARK_URL=                                # 可选，兜底跳转 URL（Notice.URL 优先）
```

`WEBCHAT_BARK_DEVICE_KEY` 为空时推送整体关闭，不影响对话。`device_key` 一旦泄露任何人都能向该设备刷推送：它只存在于 webchat 进程环境里，不写入状态文件、不出现在日志和通知正文中。若自建 Bark 反代，建议在网关层限制来源 IP；注意不要挡住 iOS 客户端注册接口。

## 推送内容与级别

通知只包含标题和一行摘要，绝不包含 Prompt 原文、Token、Cookie、文件路径或业务密钥；需要明文时通过深链回到 App 内已鉴权的会话查看。

| level | 说明 |
|---|---|
| passive | 静默入列，适合日报类 |
| active | 常规提醒，适合任务完成或进度更新 |
| timeSensitive | 专注模式下仍可透传，适合待审批/关键状态变更 |
| critical | 绕过静音/勿扰，预留给线上故障或资金/安全异常 |

## 可靠性

- **webchat→Bark**：4s 超时，网络错误或 Bark 5xx/429 重试一次，其余错误直接放弃。
- **去重**：`Notice.ID` 在 Bark 客户端按 1 小时窗口去重，状态重试不会产生重复通知；推送失败会释放去重位。
- **过期**：Bark `ttl` 默认 3600 秒，超时未送达的通知由服务端丢弃。
- 推送全链路 best-effort：webchat 重启或 Bark 不可用时通知丢失，不影响对话与任务本身。
