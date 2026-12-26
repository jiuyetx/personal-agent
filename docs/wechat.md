# 第四课 · 用 Go 接收微信消息和调度提醒

## 运行

在 Mac 登录 Tailscale，确认 Codex CLI 已登录。首次绑定需用本人微信扫码。只允许一个服务消费同一机器的消息，勿与其他客户端同时轮询同一机器人。

~~~sh
cd ~/Documents/personal-agent
go build -o bin/personal-agent ./cmd/personal-agent
./bin/personal-agent wechat login
./bin/personal-agent wechat serve
~~~

已登录时直接双击项目里的「启动微信助手.command」。终端保持打开，按 Ctrl+C 停止。登录失效时先停止旧进程，重新运行 login，再运行 serve。若手机显示配对数字，只在本机终端输入。服务没有安装开机启动项。依赖 Mac、微信网络和云端数据库。若 SSH 隧道中断，确认 Tailscale 恢复后重启服务。

## 从微信试一遍

单独发送每一行。命令和参数用半角空格分隔。

~~~text
/help
/project agent
/search Go
/ask Go | 根据笔记说明目前的开发方向
/remember 偏好 示例风格=先写 Java 再写 Go
/memories 示例风格
/remind 10m 起身走一走
/daily 08:30 学习 Go
/reminders
~~~

用 `/cancel 2` 取消列表中编号 2 的任务。`/project all` 回到全局。普通私聊与 CLI 使用独立会话，共享 PostgreSQL 长期记忆。`/reset` 仅重置微信当前项目的短期上下文。`/read ID` 读取精选索引，`/search` 和 `/read` 不调用模型，但结果会经微信发送，可能包含路径。普通对话和 `/ask` 会使用在线 Codex。`/confirm`、`/forget`、`/sync` 仅在本机执行。

## 从 Java 到 Go

1. **Controller 和适配器**。看 `internal/wechat/api.go` 的 `message`。Go 结构体字段旁的 `json:"from_user_id"` 类似 Jackson 的 `@JsonProperty`。消息 ID 可能超出有符号 long 范围，用 json.RawMessage 保留原始数字。
2. **消息消费者**。看 `bot.go` 的 `serve`。调用 `go func() {...}()` 发起一次长轮询，类似把阻塞 HTTP 请求交给 ExecutorService。结果通过 channel 交给主循环。`select` 同时等候更新、错误、重试、时钟和退出通知。只有主循环修改任务、会话和游标，避免在多个线程之间共享可变集合。
3. **业务复用**。`accept` 检查绑定者和消息 ID，`handle` 限制远程命令，随后调用与终端相同的 `cli.App.Execute`。strings.Builder 收集输出，作用近似 Java StringWriter。模型输出只当作文本，不会再作为命令执行。
4. **调度器**。`time.NewTicker` 提供节拍，类似 ScheduledExecutorService。`due(now)` 接收可替换的时间，测试不用真的等待一天。北京时间每天执行一次，停机错过多天只补最近一次。模型请求和发送仍串行，可能延迟提醒，不适合要求准点的任务。

## 状态和失败语义

- 微信凭证、最后一次上下文令牌、消息游标、最近 2048 个消息 ID、待发分段和提醒存入 `~/.config/personal-agent/wechat.json`。仅本机用户可读写，内容为明文，勿提交、分享或放进 Obsidian。只接收扫码绑定者私聊的单个文本项。
- 每次先用临时文件写入再原子替换。执行前先登记消息 ID，若此时进程崩溃，可能需要重发问题。发送失败沿用同一个 client_id，最多尝试五次，超限记录错误并放弃该段。网络超时无法保证微信端恰好收到一次。微信也可能限制主动消息。
- 输入 `go test -race ./internal/wechat` 查看测试。练习时可在 TestSchedule 增加一个恰好 08:30 创建的每日任务，验证首次触发在次日。

## Telegram 通道

`internal/wechat/telegram.go` 是同一套助手的第二种传输：命令、云端 worker、PostgreSQL 状态、去重和提醒/日报完全复用，只替换收发层。`acceptAt` 把微信消息归一化为 `incoming`，Telegram 的 `getUpdates`/`sendMessage` 走 `serveTG` 事件循环，批处理成功后才推进 `TG.Offset` 水位（与微信游标同语义）。

~~~sh
export TELEGRAM_BOT_TOKEN=...   # 或 <配置目录>/telegram.token
./bin/personal-agent telegram serve
~~~

BotFather 建 bot 后启动服务，私聊发 `/start` 完成绑定（也可用 `TELEGRAM_CHAT_ID` 预绑定）。群聊、非绑定者消息一律丢弃。token 不进状态文件；绑定的 chat id 和更新偏移存入 `telegram.json`（持久模式下随会话存 PostgreSQL，session id 为 `telegram-<bot 哈希>`）。发送按约一条/秒限速，429 按 `retry_after` 重试。Oracle 部署用 `deploy/personal-agent-telegram.service`。

云端模式下，模型答案支持流式预览：dispatch 给 worker 的 context 挂上 delta sink（`chat.WithDelta`），`Bridge` 仅在最终答复阶段请求 `stream`；`ollama-bridge` 把 Ollama 的 NDJSON 增量原样转发，`tgDraft` 按约 0.6 秒一次调用 `sendMessageDraft` 更新同一 `draft_id` 的临时草稿（上限 4096 字）。草稿是 30 秒预览、不落盘；任务结束时 `finish` 做最后一次刷新，正式回复仍走 Pending 队列的 `sendMessage`。规划、工具调用和结构化阶段不流式；旧版网关忽略 `stream` 字段时自动退回整段回复。草稿仅支持私聊，与绑定限制一致。
