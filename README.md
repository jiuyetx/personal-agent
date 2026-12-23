# personal-agent · v0.7

用 Go 写的个人命令行助手。普通对话复用已登录的 Codex CLI，知识库读取 Obsidian 的精选 JSONL 导出。普通对话默认写入 Oracle Cloud 上的 PostgreSQL，重启后使用同名会话续聊。

## 发布到 Oracle Cloud

推送 main 自动检查代码。进入 **Actions → Oracle Cloud → Run workflow**，选 main，默认 `verify` 只校验上传，选 `deploy` 才会替换服务并重启。运行凭据保留在主机，发布凭据由 GitHub 环境管理。详见[发布与回滚](docs/oracle-actions.md)和[环境变量示例](.env.example)。

## 语义记忆与混合检索

微信可用 `/agent 查记忆 我平时怎么去公司？`、`/recall 通勤方式`、`/agent 查看提醒`。本机用 `/pending` 审阅候选，`/merge 12 17 | 合并后的内容` 仅为示例，使用实际编号。云端 pgvector 缓存本机 Qwen3 Embedding 生成的 1024 维向量。

[第七课 · 语义记忆、混合检索、提醒与合并](docs/semantic-memory.md) · [向量迁移脚本](migrations/004_vectors.sql)

## 用自然语言查笔记

在微信输入 `/agent 26GB 视频归档里，为什么只读到 EOF 还不能确认成功？`。Qwen 调用只读 search_notes，Go 在当前项目内结合中文词组与语义向量检索，返回带编号的回答。用 `/project all` 可回到全局。Mac CLI 仍按原设置使用 Codex。

[第六课 · Qwen 实测、跨会话记忆和只读工具](docs/qwen-evaluation.md)

## 云端微信与本地 Qwen

微信接收进程已迁到 Oracle Cloud，使用 Mac 上的 Ollama qwen3.6:35b。Mac CLI 仍使用 Codex。微信发送 /help 查看命令，支持「明天上午九点提醒我准备面试」。云端每次请求通过私有网关调用模型，Mac 离线时提醒和 /search 仍可工作。

[第五课 · 云端部署与本地模型](docs/cloud-ollama.md) · [从云端测试模型](检查本地模型.command) · [第四课 · 初版微信接入](docs/wechat.md)

## 立即运行

在项目根目录运行。源码要求 Go 1.25 或以上，实测 Go 1.27.5 和 Codex CLI 0.146.0。

~~~sh
go run ./cmd/personal-agent
~~~

默认恢复名为 `default` 的会话。也可以用 `go run ./cmd/personal-agent -session go-study` 单独学习 Go。用 `-temporary` 跳过数据库，仅在内存保留上下文。

## 跨会话长期记忆

~~~text
/remember 偏好 讲解方式=用 Java 类比 Go
/project agent
/remember 决策 开发语言=Go
/remember 事实 近期重点=微信接入 | 30d
/memories
~~~

上面的第一条在未选择项目时保存为全局偏好。项目决策需要选定项目。使用相同的 `-project agent` 和不同的 `-session` 可以共享决策并保持各自聊天历史。普通聊天中以「请记住」开头的明确表达可自动保存，识别出的其他偏好和有冲突的新值先进入候选。详见 [第三课 · 长期记忆与 Go 并发](docs/long-term-memory.md)。

| 命令 | 行为 |
| --- | --- |
| `/memories [关键词]` | 查询有效记忆 |
| `/pending`、`/confirm 编号` | 查看并确认候选 |
| `/forget 编号` | 停用并清空指定记忆行的主题和正文。原始聊天及收件箱保留 |
| `/sync` 或 `./bin/personal-agent sync` | 从专用收件箱导入候选，刷新长期记忆展示页 |

同步目录默认为 `~/wiki/40-笔记/Personal-Agent`，可以通过 `-memory-dir` 指定另一个专用目录。启动和变更时自动导出。仅显式同步才会导入手写行。记忆以明文保存在 PostgreSQL 和本机 Markdown 中，不要输入敏感信息。

## 知识库检索

第一次可以依次输入以下内容。前两条在本机执行，第三条会把问题和命中的片段交给 Codex。

~~~text
/search 26GB EOF
/read archive-backpressure
/ask 26GB EOF | 读到 EOF 为什么还不能合并分片？
~~~

| 命令 | 行为 |
| --- | --- |
| 直接输入一行文字 | 普通对话。向 Codex 发送问题、最近 6 轮普通问答和最多 6 条已确认的长期记忆 |
| `/search 关键词` | 离线检索，默认返回 5 条。中文短词之间用空格分隔 |
| `/read ID` | 只从索引读取该 ID 对应的记录，无法按路径打开文件 |
| `/ask 关键词 \| 问题` | 独立提问，最多发送 3 条记录的 ID、标题、日期和各 200 字符左右的片段。无命中就不调用模型 |
| `/project java`、`/project all` | 切换检索与记忆范围。持久会话的聊天历史也随项目切换 |
| `/history` | 显示当前会话参与续聊的最近 6 轮 |
| `/reset` | 开始新的上下文，之前保存的记录仍留在数据库 |
| `/help`、`/quit` | 查看帮助、退出 |

普通对话不会自动附上本地检索结果。`/ask` 不读取或写入普通聊天历史。要追问同一份资料，请再用一次 `/ask`。模型调用上限 90 秒，等待期间按 Ctrl+C 可以取消当前请求。普通聊天会将问题和回答以明文写入私有 PostgreSQL 表，未设置自动过期。历史中的最近 6 轮随下一次普通问题发送给 Codex。未指定项目时使用原有会话历史，选择项目后按项目和会话名隔离。Codex 仍使用在线服务，发送前请判断资料是否适合提供给模型。

## 构建和单次调用

~~~sh
go build -o bin/personal-agent ./cmd/personal-agent
./bin/personal-agent -project java -limit 2 search 防抖
./bin/personal-agent read archive-backpressure
./bin/personal-agent -index testdata/sample.ndjson search 茶会
./bin/personal-agent -index testdata/sample.ndjson ask '茶会 | 在哪里集合？'
~~~

参数放在子命令前。`-index` 优先于环境变量 `PERSONAL_AGENT_INDEX`，默认路径为 `~/wiki/.knowledge/index.jsonl`。每次检索都重新打开索引，Obsidian 刷新后无需重启。数据范围由导出工具决定，不扫描整个库，不改写原笔记。当前实现为关键词匹配，暂不做向量检索。

如果缺少索引，先执行 `~/wiki/刷新知识库.command`，或用上面的样例。若模型不可用，检查 `codex login status` 和网络。调用使用临时目录、标准输入、只读沙箱与临时会话，忽略自定义 Codex 配置，关闭 shell、联网搜索、应用、插件、记忆和子代理。依赖自定义模型代理的环境需要另写适配器。离线检索不依赖 Codex。

## 开发

~~~sh
go test -race ./...
go vet ./...
go test -v ./internal/cli -run TestLocalAndRemoteBoundary
~~~

默认测试使用本地示例和替身模型。跟着 [从 Java 读懂这套 Go 代码](docs/java-to-go.md) 走一遍请求。

| 位置 | 职责 |
| --- | --- |
| `cmd/personal-agent` | 解析参数、组装对象、选择单次或交互模式 |
| `internal/cli` | 命令分发，控制哪些字段可以发给模型 |
| `internal/chat` | 会话、模型接口和 Codex 适配器 |
| `internal/memory` | 提取规则、后台处理、召回和 Markdown 同步 |
| `internal/postgres` | SSH 隧道、pgx 连接池、会话加载、乐观锁与事务 |
| `internal/knowledge` | 读取、校验和排序知识库记录 |

## 重启续聊

~~~sh
./bin/personal-agent -session go-study
# 输入一条消息，等助手回复后用 /quit 退出
./bin/personal-agent -session go-study
# 输入 /history 确认恢复内容，再直接追问
~~~

Mac 通过 Tailscale 访问 Oracle 主机的 SSH 服务。每个进程建立私有 Unix 套接字，转发到该主机的 127.0.0.1:5432。没有开放公网数据库端口。应用退出时关闭连接池和转发。若隧道中断，请检查 Tailscale 后重启同名会话。数据库不可用时会明确报错。独立的 search、read、ask 子命令可直接运行。

本机配置位于 ~/.config/personal-agent 下。postgres.json 包含 user、password、database、ssh_config（绝对路径）、ssh_host，权限为 600。ssh.conf 定义 osaka-db 别名，使用现有 SSH 身份并严格检查主机密钥。两份文件均不属于仓库，不要将它们提交或发给模型。当前配置用于本人交互使用，无人值守部署时应单独分配受限的 SSH 身份。

数据库 personal_agent 和同名登录角色已创建。建表脚本 [001_sessions.sql](migrations/001_sessions.sql) 仅用于该独立数据库，包含收紧 PUBLIC 权限的语句，不要套用到其他数据库。

[002_memory.sql](migrations/002_memory.sql) 新增长期记忆、后台任务和导入回执三张表，本机连接的数据库已执行。显式运行真实数据库测试会保留 integration-、memtest- 前缀的模拟会话和项目记录，请使用隔离的测试数据库。应用账号可清理向量缓存，不能直接删除会话或记忆原始行。

~~~sh
PA_TEST_CONFIG="$HOME/.config/personal-agent/postgres.json" go test -race -count=1 -v ./internal/postgres
~~~

继续阅读 [第二课，从 Java 事务到 Go 会话持久化](docs/session-postgres.md)。云端微信已接入 Redis 和 RabbitMQ。
