# Personal Agent

用 Go 编写的自托管个人助手。通过终端或微信查询自己的笔记、延续对话、管理提醒与学习计划。知识库使用你选出的 Markdown 笔记索引。微信端可以把推理交给私有网络中的 Ollama。

网页聊天支持 GitHub 登录、SSE 流式回复和运维链路查询。聊天按账号隔离，无法访问或同步个人笔记。

## 仓库结构

| 组件 | 入口 | 验证方式 |
| --- | --- | --- |
| Go 服务 | `cmd/personal-agent`、`cmd/webchat`、`internal/` | 在根目录运行 `go test ./...` |
| [Web 与 Cloudflare Worker](web/README.md) | `web/src/`、`web/edge/worker.js` | 在 `web/` 运行 `npm ci --ignore-scripts`、`npm test`、`npm run test:e2e` |
| [iOS](ios/README.md) | `ios/PersonalAgent.xcodeproj` | 在 `ios/` 运行 `bash ../.github/ci/ios.sh` |

[CI 与发布流程](docs/ci.md) 在 PR 和合并到 main 后检查 Go 服务、数据库、Web 和发布脚本。main 检查通过且生产配置齐全时，依次发布 Oracle Cloud 的 Webchat、Agent 和 Cloudflare Worker。iOS 测试和未签名构建在本地 Mac 上按需运行。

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
| [回顾与接着做](docs/episodic-memory.md) | 问「上次做到哪了？」或用 `/episodes 上周 老王 方案` 找记录，发 `/resume 编号` 接着做。微信还可查看计划与后台任务的下一步 |
| 创建微信提醒 | 输入「明天上午九点提醒我读书」，用 `/reminders` 查看 |
| 微信后台任务 | `/task watch 10m 24h 关键词` 监控笔记变化，`/task review 25m 关键词` 分阶段复习，`/task list` 查看任务。 [暂停、恢复与失败重试](docs/background-tasks.md) |
| 定时任务 | `/schedule @daily 08:30 \| 喝水` 到点提醒，`/schedule run every 2h \| 总结笔记` 到点执行。支持 once/every/cron 周期。 [时间表达式与投递规则](docs/scheduled-tasks.md) |
| 微信工具和审批 | `/tools` 查看权限，`/tools pending` 查待审批操作，`/tools audit` 查记录。 [工具清单与审批示例](docs/tool-approvals.md) |
| 制定与跟踪计划 | 微信用 `/plan` 生成草稿，核对后用 `/approve` 确认操作。用 `/progress` 查看进度，`/done 计划编号 步骤号 [实际分钟]` 打卡 |
| 微信学习工具 | `/learn week [日期]` 查进度，`/learn notes 关键词` 查精选笔记，`/learn quiz [考点]` 查已提交测验的统计。 [权限与审计](docs/learning-tools.md) |
| 微信测验 | `/quiz go` 领题，`/answer 题号 答案` 作答，`/quiz history` 查当前项目。 [题库、评分与复核](docs/learning-quiz.md) |
| 学习教练 | `/coach 45` 分解完成率变化并给出两套复习安排，`/coach 45 recap` 另查反复顺延和隔周错题，`/coach 45 multi` 查看多角色笔记复习。 [指标归因和时间预算](docs/learning-diagnosis.md) · [多角色编排](docs/learning-coach-orchestration.md) |
| 执行与复测 | `/coach choose 草稿编号 a` 选方案，`/approve 草稿编号 track` 确认。首次练习按提示发 `/quiz diagnose 计划编号 go`，`/retest` 查看七天复测。 [复习闭环与截图校对](docs/learning-coach-execution.md) |
| 学习数据质量 | `/dataops` 查看同步水位和异常，`/dataops on` 开启当前项目的定期预警，`/dataops off` 关闭。 [数据质量和恢复规则](docs/learning-dataops.md) |
| 错题复习证据 | `/quiz explain 题号` 在当前项目检索原理笔记和反例。 [Agentic RAG 与评测](docs/learning-review-rag.md) |
| 学习指标与 ChatBI | 微信发 `/learn ask 上周完成率`，再发 `/learn ask 按主题拆开`。 [多轮追问与 Java 对照](docs/learning-chatbi.md) |
| 离线学习周报 | `go run ./cmd/personal-agent -learning-events testdata/learning-events.ndjson -project go learn week 2026-12-14`。 [学习事件与周报](docs/learning-events.md) |
| 收取每日简报 | 微信用 `/brief` 查看晨报，或用 `/digest on 08:30 21:00` 启用定时推送，时间为北京时间 |

持久会话使用 PostgreSQL 保存历史和长期记忆。笔记问答先按项目筛选，再结合词法和可用的向量检索选择引用。确认后的计划可通过 Mac 网关归档为 Markdown。

[学习教练 W1–W14 实现与验收](docs/learning-coach-roadmap.md) · [学习教练 W12 验收、架构评审与演示](docs/learning-coach-w12.md)

`/coach stats` 查看当前项目的方案送达、选择、确认和采纳率。 [问法回归与试用统计](docs/learning-coach-trial.md)

微信发 `/trial guide` 进入 Go 并发两组四轮试用，每轮按提示填写决策秒数和选择。发 `/coach review go 30` 同屏查看试用意向、项目采纳率和七天复测，`/trial review go 30` 查看配对明细及顺序影响。 [集中验收](docs/learning-coach-trial.md#集中验收) · [自选任务](docs/learning-coach-trial.md#配对试用)

## 运行方式

| 模式 | 依赖 |
| --- | --- |
| 多用户网页 | 独立 Webchat API、PostgreSQL、GitHub OAuth、Cloudflare Worker、聊天专用模型中继 |
| [iOS 登录](docs/ios-login.md) | Google 和 GitHub 身份验证，复用 Webchat 会话和云端对话 |
| [iOS Google 连接器](docs/ios-connectors.md) | Webchat 登录、独立的 Google Web OAuth 客户端、Gmail API 与 Calendar API |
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

各环境的部署与运维文档在仓库外单独保存。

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

## PR 检查

每次新建或更新 PR，在 **Checks → PR review** 的运行摘要查看代码审查和单测建议。报告按改动定位未覆盖的 Go 语句块，列出建议输入和断言。对可识别的命令判断、SSE 协商和整数阈值生成 Go 表驱动单测草稿。请先核对预期值。CI 不执行草稿，不改写分支，也不把代码发送给外部模型。完整清单可从运行页下载 `pr-review`。

CI 检查 Go 格式、依赖、go vet、Staticcheck、竞态、离线评测、临时 PostgreSQL、Web 单测和浏览器交互，并测试发布器的校验及回滚行为。PR 和合并检查都没有生产发布步骤。发布仅通过 GitHub Actions 手动触发。
