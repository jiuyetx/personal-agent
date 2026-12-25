# 个人学习教练 · 学习事件与周报

在仓库根目录用合成数据生成周报。命令只读取给定的本地文件，无需模型、微信或 PostgreSQL。

~~~sh
go run ./cmd/personal-agent -learning-events testdata/learning-events.ndjson -project go learn week 2026-12-14
go test ./internal/learning ./cmd/personal-agent
~~~

日期可以是目标周中的任意一天，省略时使用当前周。以北京时间周一至周日分组，命令执行时刻为观察时间。样例包含一次撤销后重做、一次跨周补完和一行重复投递。预期为 10 项到期，6 项按时完成，截至观察时 8 项完成，其中 2 项逾期补完。3 项曾顺延，共顺延 4 次。

## 数据与统计口径

| 字段 | 含义 |
| --- | --- |
| owner、project | 精确匹配所有者和项目。默认所有者为 local，空项目表示默认项目 |
| id、sequence | 同一范围内各自唯一。相同 id 和内容的重复投递只算一次。相同发生时间按 sequence 从小到大处理 |
| root、step | 由 plan_id 与正整数 step 组成。root 始终指向首次确认的任务，step 指向本条事件作用的步骤 |
| kind | confirmed 确认任务，completed 完成当前步骤，undone 撤销当前步骤的完成状态，carried 顺延当前步骤 |
| next、due_date | 确认时提供到期日。顺延时提供新步骤和更晚的到期日。日期格式为 YYYY-MM-DD |
| planned_minutes | 确认任务时保存原计划分钟数，每步 1–240。顺延不重复计算，旧事件缺失时显示未知 |
| actual_minutes | 仅本人在完成时填报，每步 1–1440 分钟。省略即未知，不用计划时长、消息间隔或试用决策时间补算 |
| occurred_at、recorded_at | RFC 3339 时间，分别表示发生和记录。两者均须在观察时点或之前，记录时间不得早于发生时间 |

到期日结束时才进入分母。周日任务在周一零点到期。顺延副本沿用原任务所在周，下一周不会重复计算。周报用原截止时间之前的状态计算按时完成，按观察时点的状态统计完成总数和逾期补完。原截止后撤销会改变当前完成数，历史按时完成数仍按原截止时计算。周报会用观察时点前已收到的迟到事件重建历史。没有到期任务时，显示暂无数据。

## W2 · 在微信查询

发送 `/learn week` 查本周。发送 `/learn week 2026-12-14` 查指定日期所在周。先用 `/project` 选项目。普通计划的 `/approve` 每个步骤产生一条确认事件。`/done` 和 `/undo` 仅在状态改变时产生事件。`/carry` 先保存草稿，确认后才写顺延事件，副本继续归属原任务的到期周。

~~~mermaid
flowchart LR
    P["/plan 生成草稿"] -->|" /approve 确认，记录计划分钟"| O["待完成"]
    O -->|"/done 可附实际分钟"| D["已完成"]
    D -->|"/undo 清除当前完成标记与用时"| O
    O -->|"/carry 原步骤仍待完成"| C["顺延草稿"]
    C -->|"/approve 原步骤标记已顺延"| N["新步骤待完成，沿用根任务"]
    N -->|"/done"| D
~~~

例如两项各计划 20 分钟，先发 `/done 123456789abc 1 27`，再发 `/done 123456789abc 2`。用 `/progress 123456789abc` 可立即看到第一项实际 27 分钟、第二项用时未知。原到期日结束后，周报显示计划 40 分钟，实际已记录 27 分钟，覆盖 1/2 个已完成步骤。计划用时按已到期的根任务统计，实际用时按其中当前已完成的根任务统计，部分记录只报已知小计和覆盖项数。

重复打卡不会覆盖最初记录。`/undo` 会撤销该步骤的完成状态及本次用时，重新完成时按新打卡时间和填报值统计，未填写仍为未知。原记录保留在事件流中，可按撤销前的观察时点重放。截止后撤销再打卡可能改变当前逾期补完数。

首次启动在 PostgreSQL 记录采集时间，并从此前的计划状态导入一次快照。已顺延的链只导入当前步骤。能追溯原计划时按原日期显示截至观察时的完成状态。源计划已被清理时，单列首次到期日未知的任务。快照中的步骤不计入完整事件的完成率和顺延率。后续操作仍会更新它们的状态。

~~~mermaid
sequenceDiagram
    participant W as 微信消息循环
    participant P as PostgreSQL
    W->>P: 锁定账号状态 FOR UPDATE
    W->>P: INSERT 消息收据 ON CONFLICT DO NOTHING
    alt 首次处理
        W->>W: 应用命令，生成事件和待回复
        W->>P: 追加事件并更新计划状态及待回复
        W->>P: COMMIT
        W->>W: 提交后由待发送队列回复
    else 已处理
        W->>P: 读取已提交状态
    end
~~~

## 数据迁移与重启验证

学习事件表始于 [006_learning.sql](../migrations/006_learning.sql)。升级服务前按顺序应用后续学习迁移，包含 [013_learning_weekly.sql](../migrations/013_learning_weekly.sql) 和 [014_learning_minutes.sql](../migrations/014_learning_minutes.sql)。014 给只读指标视图追加两个时间字段，周统计视图同步追加分钟数和有记录的项数，旧事件的缺失值保持为空。PostgreSQL 持久化学习事件、消息收据和计划状态。微信登录凭据仍由本机私有配置提供。回滚到旧版期间产生的更改缺少事件记录，恢复新版前应核对这段时间的进度，不从现状补造事件。

下列脚本使用 Tailscale 上的临时 PostgreSQL 库，生成合成微信消息并执行命令入口。它会重建连接池和助手实例，测试清空近期消息缓存后的重投、并发重复、提交失败后的重试和不同项目的查询。测试结束会清理临时库。无需登录微信或调用模型。

~~~sh
./deploy/check-learning.sh
go test -race -count=1 ./...
~~~

## Java 与 Go 对照

- **领域事件与读模型。** Java 可以用 record 表达事件，用投影器构建周报。Go 用带 JSON tag 的 struct 明确文件契约，`Replay` 折叠事件，`WeeklyReport` 聚合状态。以后可以替换读取层，重放逻辑仍接收切片。 [事件与重放](../internal/learning/event.go)
- **复合键。** Java 常用 record 作为 HashMap 的键。Go 的 `StepRef` 只含 string 和 int，可以直接用作 `map[StepRef]StepState` 的键。原步骤和顺延副本的关系由显式字段表达。 [统计逻辑](../internal/learning/report.go)
- **稳定排序与测试。** Java 的 Comparator 可先比时间再比序号。Go 用 `slices.SortFunc`。重放先收集有权限范围内的可见事件，再排序，输入切片保留原顺序。测试将不同输入和期望放进数组，用 `t.Run` 逐个执行，类似 JUnit 的参数化测试。 [事件测试](../internal/learning/event_test.go)
- **事务边界。** Java 可以用 `@Transactional` 包住业务状态、事件表和发件箱更新。Go 的 `pgx.BeginFunc` 将 `pgx.Tx` 显式传给所有 SQL。回调返回错误即回滚。微信回复留在持久化队列里，事务期间没有调用外部接口。 [事务实现](../internal/postgres/learning.go)
- **两层幂等。** 数据库以账号和消息键做主键，重试命中已有收据时跳过命令。与只在 JVM 用 `ConcurrentHashMap` 或只在 Go 用 `map` 去重相比，数据库主键在重启后仍有效。新的消息再次发 `/done`，由领域状态判断无变化，因此也不会追加完成事件。
- **读模型。** PostgreSQL 只读视图提供事件流，按账户与项目查询。Go 复用 W1 的周报投影，避免同时维护两套周起止、撤销和跨周口径。日志增长后，可以按可观测的延迟再决定是否做投影表。

练习时可以改两条样例。让补完发生在下一周，再换周查询，验证根任务只在原到期周统计。然后保留重复行的 id，改它的事件类型，观察报告如何拒绝冲突。
