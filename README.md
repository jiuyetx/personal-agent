# Personal Agent

用 Go 编写的自托管个人助手。通过终端或微信查询自己的笔记、延续对话、管理提醒与学习计划。知识库使用你选出的 Markdown 笔记索引。微信端可以把推理交给私有网络中的 Ollama。

## 快速体验

需要 **Go 1.25+**。在仓库根目录执行以下命令，直接用随附的虚构笔记试跑离线检索。

```sh
go run ./cmd/personal-agent -index testdata/sample.ndjson search 茶会
go run ./cmd/personal-agent -index testdata/sample.ndjson read tea-001
```

如果已登录 Codex CLI，可以启动临时对话。输入 `/help` 查看命令，`/quit` 退出。临时模式的上下文随进程结束清除。

```sh
go run ./cmd/personal-agent -temporary -index testdata/sample.ndjson
```

## 能做什么

| 场景 | 入口 |
| --- | --- |
| 查笔记和出处 | `/search 茶会`、`/read tea-001`、`/agent 茶会在哪里举行？` |
| 延续对话和管理记忆 | 用 `-session` 选择持久会话，用 `/recall` 查已确认的记忆。通过 `/project` 切换项目 |
| 创建微信提醒 | 输入「明天上午九点提醒我读书」，用 `/reminders` 查看 |
| 制定与跟踪计划 | 微信用 `/plan` 生成草稿，核对后用 `/approve` 确认操作。用 `/progress` 查看进度 |
| 微信学习工具 | `/learn week [日期]` 查进度，`/learn notes 关键词` 查精选笔记，`/learn quiz [考点]` 查已提交测验的统计。 [权限与审计](docs/learning-tools.md) |
| 微信测验 | `/quiz go` 领题，`/answer 题号 答案` 作答，`/quiz history` 查当前项目。 [题库、评分与复核](docs/learning-quiz.md) |
| 学习教练 | `/coach 45` 汇总进度、错题和笔记，给出复习建议。 [多角色编排和并发](docs/learning-coach-orchestration.md) |
| 学习数据质量 | `/dataops` 查看同步水位和异常，`/dataops on` 开启当前项目的定期预警，`/dataops off` 关闭。 [数据质量和恢复规则](docs/learning-dataops.md) |
| 错题复习证据 | `/quiz explain 题号` 在当前项目检索原理笔记和反例。 [Agentic RAG 与评测](docs/learning-review-rag.md) |
| 学习指标与 ChatBI | 微信发 `/learn ask 上周完成率`，再发 `/learn ask 按主题拆开`。 [多轮追问与 Java 对照](docs/learning-chatbi.md) |
| 离线学习周报 | `go run ./cmd/personal-agent -learning-events testdata/learning-events.ndjson -project go learn week 2026-12-14`。 [学习事件与周报](docs/learning-events.md) |
| 收取每日简报 | 微信用 `/brief` 查看晨报，或用 `/digest on 08:30 21:00` 启用定时推送，时间为北京时间 |

持久会话使用 PostgreSQL 保存历史和长期记忆。笔记问答先按项目筛选，再结合词法和可用的向量检索选择引用。确认后的计划可通过 Mac 网关归档为 Markdown。

## 运行方式

| 模式 | 依赖 |
| --- | --- |
| 本地检索 | Go 和 JSONL 索引。仓库内含 [样例数据](testdata/sample.ndjson) |
| CLI 对话 | 已登录的 Codex CLI。持久模式还需 PostgreSQL |
| 微信云端模式 | Linux 服务、微信扫码绑定、PostgreSQL、Redis、RabbitMQ，以及通过私有网络可达的 Ollama 网关 |

```mermaid
flowchart LR
    CLI["终端"] --> Agent["Personal Agent"]
    WeChat["微信"] --> Agent
    Notes["精选笔记索引"] --> Agent
    Agent --> DB["PostgreSQL / pgvector"]
    Agent -->|"终端问答"| Codex["Codex CLI"]
    Agent -->|"微信推理"| Bridge["私有网关"]
    Bridge --> Ollama["Ollama"]
```

云端部署示例使用 Oracle Cloud Linux ARM64，Mac 通过 Tailscale 提供 Ollama 网关。GitHub Actions 负责测试、构建和手动发布。部署前需配置目标主机、运行凭据和数据库迁移。 [云端架构](docs/cloud-ollama.md) · [部署与回滚](docs/oracle-actions.md)

## 配置与数据

- `PERSONAL_AGENT_INDEX` 指定笔记索引，`-index` 可以覆盖。索引每行一个 JSON 对象，可参考随附样例。
- `PA_CONFIG_DIR` 指定运行配置的绝对路径，默认是 `~/.config/personal-agent`。微信凭据、数据库配置和网关密钥存放在运行主机。 [变量示例](.env.example)
- 普通对话会按当前模型和会话设置发送问题、近期对话、摘要及相关记忆。笔记问答会发送命中的片段。CLI 的 Codex 调用使用在线服务，微信云端模式使用配置的 Ollama 网关。持久模式的聊天和记忆以明文存储。

## 评测与性能

| 交付物 | 内容 |
| --- | --- |
| [自动化 Eval](docs/eval.md) | 64 条离线边界用例，覆盖证据召回、引用校验和计划写入边界 |
| [失败 Trace](docs/trace-evidence-loss.md) | 重放真实旧版与当前版本，定位一次命中笔记后仍漏答的问题 |
| [延迟与成本](docs/benchmark.md) | 在 Oracle Cloud 测量应用处理耗时，覆盖 Ollama 推理和双并发下的 RAG 成功率 |

## 开发

```sh
go test -race ./...
go vet ./...
```

默认测试使用合成数据和替身服务。代码入口在 `cmd/personal-agent` 和 `cmd/ollama-bridge`，数据库结构在 `migrations/`。 [代码导读](docs/java-to-go.md)

- [笔记检索与引用](docs/rag-recall.md)
- [长期记忆与项目隔离](docs/long-term-memory.md)
- [计划确认与归档](docs/agent-loop.md)
- [简报、进度和会话摘要](docs/proactive-assistant.md)
