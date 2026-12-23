# 第五课 · 云端接微信，Mac 跑 Qwen

## 运行方式

微信 → Oracle Cloud Go 服务 → Tailscale → Mac 网关 → Ollama。微信普通对话和 /ask 使用 qwen3.6:35b。Mac 终端的本地 CLI 仍沿用原有 Codex 配置。云端没有 Codex 登录态，也没有模型自动回退。

- 微信服务随云主机启动。PostgreSQL 保存会话、记忆、提醒、微信游标、待处理任务和待发回复。微信账号凭证保留在服务账号的私有配置中。Redis 提供 90 秒租约和 24 小时消息去重缓存。RabbitMQ 专属虚拟主机 personal_agent 的 pa_chat 队列只传递任务编号。
- 普通聊天和 /ask 异步执行。模型不可用会收到提示，恢复后需重新发问。知识库 /search、/read、/reminders、/cancel 和规则支持的提醒不依赖模型。云端仍需微信接口和数据库、中间件正常在线。
- Mac 的 launchd 用户任务 local.personal-agent.ollama 只监听私有 bridge.json 的 Listen 地址。只接受来自 Peer 且携带专用密钥的 POST /chat 和 /embed 请求。固定转发到 127.0.0.1:11434 的对应接口，不提供拉取、删除、枚举模型接口。Mac 要保持登录、联网、唤醒，Ollama 服务需要运行。不要将 11434 或 11435 加入公网转发。
- local.personal-agent.index 监视 ~/wiki/.knowledge/index.jsonl 的变化，每小时补查一次，rsync 使用校验和与增量传输。只上传精选文本，不上传整库。原有每日刷新计划不变。手写记忆收件箱仍由本机 /sync 导入。云端新增记忆在下次本机同步或启动 CLI 后更新展示页。
- 云端会保存明文对话、提醒及精选知识。请勿在聊天中输入私钥和口令。模型在本地生成，输入输出仍会经过微信和云主机。

## 使用与检查

分别发送「明天上午九点提醒我准备面试」「每天晚上八点半提醒我读书」「十分钟后提醒我喝水」。收到包含编号的确认才表示创建成功。北京时间，支持今天、明天、后天、每天及相对时间。复杂星期或节假日规则尚不支持。每日提醒跨多日停机后只补一次。

~~~sh
ollama list
tailscale status
launchctl print gui/$(id -u)/local.personal-agent.ollama
ssh -F ~/.config/personal-agent/ssh.conf osaka-db 'systemctl is-active personal-agent; sudo journalctl -u personal-agent -n 10 --no-pager'
~~~

双击项目里的「检查本地模型.command」由云端发起不带私人数据的测试，不发微信。403 检查 Tailscale 来源及密钥，424 检查模型是否已经下载，503 检查 Ollama。网关没有模型管理权限。不要重新启动本机微信轮询。若需要回迁，先停止云端服务，从 agent.wechat_state 恢复最新状态并保留账号配置，核对待处理 Jobs 后再移除本机 cloud.active 标记。直接重用旧游标可能重复消费。

## 对照 Java 读代码

1. [chat.Model](../internal/chat/session.go) 对应 Java 的模型接口。Bridge 实现 Complete 后即可赋给接口变量，不必显式声明 implements。网关只负责把 Request 转成 Ollama 的 messages。
2. [cloud.go](../internal/wechat/cloud.go) 的 publish 类似 RabbitTemplate 配合 publisher confirms。先在 PostgreSQL 保存任务，再发编号，启动时补投未完成任务。finish 先保存结果再手工 ACK，重复编号在任务已不存在时直接 ACK。若模型会话提交成功但结果未持久化就崩溃，仍可能重复推理。
3. [bot.go](../internal/wechat/bot.go) 的 select 同时接收长轮询结果、队列任务、回复、时钟和退出通知。模型工作协程只操作复制的会话，主循环独占提醒和发送队列。相比 Java 的单线程事件循环加后台 Executor，channel 在这里负责把结果交还主循环。
4. [natural.go](../internal/wechat/natural.go) 使用显式传入的时间，像给 Java 服务注入 Clock。测试覆盖跨年、中文半点与相对时间。
5. systemd 每 15 秒接收一次健康通知，检查 PostgreSQL、Redis 租约、MQ 连接和微信最近成功轮询时间。异常退出后自动重启，Mac 模型离线不会触发云服务重启。
