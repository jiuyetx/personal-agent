# 个人学习教练 W3 · 工具注册、权限和审计

在微信用 `/project` 选择学习项目后，可以直接使用以下命令。

| 微信命令 | 注册工具 | 数据来源 |
| --- | --- | --- |
| `/learn week [YYYY-MM-DD]` | learning_progress | PostgreSQL 学习事件的周报投影 |
| `/learn notes 关键词` | learning_notes | 当前项目内最多 3 条 Obsidian 精选索引摘录 |
| `/learn quiz [考点]` | learning_quizzes | QuizReader 从 PostgreSQL 读取已提交次数、通过数和待复核数。 [微信测验](learning-quiz.md) |
| `/learn ask 问题` | learning_metrics | 当前项目的学习指标聚合。 [Text2SQL](learning-text2sql.md) |

使用 `/project all` 后，学习工具读取空项目标签的默认范围。已有的 `/search` 全库查询语义保留。查询笔记展示标题、编号和摘录，省略文件路径。笔记内容只作为引用展示。W3 的工具没有模型调度入口，也没有调用命令、调用其他工具或自动审批的能力。

## 权限和调用流程

~~~mermaid
sequenceDiagram
    participant W as 微信已绑定私聊
    participant R as 学习工具注册表
    participant A as PostgreSQL 审计
    participant D as 只读仓储
    W->>R: 应用确定账号、项目、消息编号
    R->>A: 以账号和请求编号登记
    alt 首次调用
        R->>R: 检查账号、工具名、访问类型与参数
        opt 查询获准
            R->>D: 查询当前项目
            D-->>R: 返回报告、摘录或测验统计
        end
        R->>A: 记录结果和原因码
        R-->>W: 返回结果
    else 重复投递
        A-->>R: 增加重复次数
        R-->>W: 跳过查询和新回复
    end
~~~

微信先验证绑定者、私聊和目标机器人。注册表收到的账号与项目来自这个可信入口。工具参数只接受一个 JSON 对象，其中最多一个已声明的字符串字段。额外字段、重复键、嵌套对象和尾随内容都会拒绝。字段不能指定账号、项目、任意文件路径或下一步动作。只有已注册的只读工具能访问仓储。回传内容也会检查项目范围。

笔记摘录和内容指纹由同一次索引读取产生。`/learn notes` 入队和每次出箱都要复核项目、有效期、撤权状态和内容版本。切换项目后，待发的周报、指标、答卷和截图校对内容也会被拦截。

审计保存账号标识、项目、派生消息编号、已知工具名、访问类型、时间、结果、原因码和重复次数。认证失败的外部微信消息在入口被丢弃。已进入工具层的未知工具名统一记录为 unknown，不保留请求原文。审计不存搜索词、笔记正文、答案或驱动异常文本。

审计登记失败时不调用仓储。查询完成后，审计先记录结果，微信再保存回复。同一消息始终最多执行一次，重复投递会增加原记录的重复次数。若进程在登记后中断，审计可能停在 started。若在完成审计后、保存回复前中断，该次查询已执行，但可能没有回复。两种情况下都可发送一条新消息重查。

## Java 对照

| Java 的写法 | 这套 Go 代码 |
| --- | --- |
| Controller 从 Spring Security 取得当前用户，再校验请求 DTO | 微信入口构造 scope。工具参数单独解析，不接收身份字段 |
| 用 Spring Bean 实现 Repository 接口，构造注入到 Service | `ProgressReader`、`NoteReader`、`QuizReader` 和 `Audit` 由消费方声明。类型实现同签名方法即可赋给接口。微信启动时把现有 PostgreSQL Store 和 Obsidian Index 传给构造函数 |
| 通过 `Map<String, Tool>` 选择已注册的实现 | `map[string]handler` 只在构造时填入已经审查过的三个读工具 |
| AOP 拦截授权和审计 | `Registry.Invoke` 显式调用登记、权限检查、仓储和审计完成操作。可以直接从代码看出每个失败分支会不会读数据 |
| 唯一索引配合幂等记录 | `(session_id, request_id)` 是 PostgreSQL 主键。并发重投时只有最先成功插入的请求执行查询，其余仅更新重复次数 |

注册表测试可以注入替身仓储。W6 将已实现 QuizReader 的 PostgreSQL Store 注入构造函数，沿用相同的授权和审计。 [注册与接口](../internal/tools/learning.go) · [微信装配](../internal/wechat/learning.go) · [PostgreSQL 审计](../internal/postgres/tool_audit.go)

## 验证与发布

~~~sh
go test -race -count=1 ./...
go vet ./...
./deploy/check-learning.sh
~~~

离线测试覆盖错账号、写入和建议权限、未知工具、参数注入、越界结果、原文中的命令、重投和审计失败。隔离 PostgreSQL 测试会从微信命令入口查询，并核对成功、拒绝、无效参数、仓储未接入和重复次数。发布前在目标库运行 [007_learning_tool_audit.sql](../migrations/007_learning_tool_audit.sql)，随后更新微信服务。
