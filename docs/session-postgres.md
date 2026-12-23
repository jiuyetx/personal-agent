# 第二课 · 让两个 Go 进程接着聊

先启动 `./bin/personal-agent -session go-study`，告诉助手一个临时代号，等收到回复后输入 `/quit`。再次执行相同命令，先用 `/history` 看恢复了什么，再问代号。两个进程之间共享的只有 PostgreSQL 中的记录。

## 从请求顺序理解事务边界

1. [Session.Reply](../internal/chat/session.go) 调用 `Store.Load` 取得版本和最近六轮问答。读完即释放查询使用的连接。
2. 调用 Codex。此时没有持有数据库事务。模型失败、回复为空或请求被取消时，历史保持不变。
3. [Store.Commit](../internal/postgres/store.go) 在一个短事务中检查版本、更新会话、插入一整轮问答。事务提交成功，终端才显示回答。
4. 如果提交期间断网，客户端可能不知道数据库是否提交成功。用 `/history` 检查，再决定是否重试，不自动重复调用模型。

如果用 Spring，可以让外层 Service 编排流程，另一个 Bean 用 `@Transactional` 保存结果。把整个对话入口都包进事务会让等待模型的时间占用数据库连接。Go 这里显式传递事务对象。

## 从 HikariCP 到 pgxpool

[connect.go](../internal/postgres/connect.go) 中的 `pgxpool.Pool` 类似应用级 DataSource。每个 CLI 进程持有一个池，最多三个连接。`Ping` 会验证数据库可达性，`defer store.Close()` 在程序退出时释放连接池和 SSH 隧道。

| Java 经验 | Go 写法 | 什么时候释放 |
| --- | --- | --- |
| try-with-resources 管理 ResultSet | `defer rows.Close()` | Load 函数返回时 |
| TransactionTemplate.execute | `pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {...})` | 回调返回 nil 时尝试提交，错误时回滚 |
| PreparedStatement 参数 | SQL 写 `$1`、`$2`，调用时传入参数 | pgx 处理参数绑定 |
| Optional 或可空字段 | `var q, a *string`，扫描时传 `&q, &a` | LEFT JOIN 无匹配行时保留 nil |
| 乐观锁 @Version | `WHERE id=$1 AND revision=$2 RETURNING revision` | 更新没有返回行时报告冲突 |

`ctx` 负责传递超时和取消信号。它不自动绑定数据库事务。回调里的每条 SQL 都要经由 `tx` 执行，若写成 `pool.Exec`，可能拿到另一条连接，破坏原子性。项目给单次数据库操作 8 秒期限，模型及读写的整轮预算为 90 秒。

## 为什么重启后只恢复六轮

[建表脚本](../migrations/001_sessions.sql) 里，`agent.sessions` 记录每个会话当前的 revision 和最近一次重置的版本。`agent.turns` 用会话名和版本号组成主键，保存完整问答。数据库保存的条数与模型上下文窗口相互独立。

假设已经保存 8 轮。查询先取版本 8 到 3，再按 3 到 8 的顺序交给模型。执行 `/reset` 后，当前版本和重置位置同时变成 9。新问题保存到版本 10，之后只会读取版本大于 9 的内容。旧记录依然存在。

## 两个终端同时发消息

假设两个终端都读到了版本 8。A 和 B 各自调用模型，A 先提交，版本变成 9。B 再用版本 8 更新就没有匹配行了。Go 通过 `errors.Is(err, pgx.ErrNoRows)` 判断这一情况，转成业务层的 `chat.ErrConflict`。B 不会把根据旧历史生成的回复接到新对话上。

[真实数据库测试](../internal/postgres/store_test.go) 里用两个 goroutine 和一个带缓冲的 channel 收集结果。类似提交两个 Java Callable，再分别取回 Future 的结果。这里要求恰好一次成功、一次版本冲突。测试还特意让问题包含 PostgreSQL text 拒绝的 NUL 字符，确认写入失败时版本一起回滚。

## 动手练习

在 [会话单元测试](../internal/chat/store_test.go) 中把存储替身改成在提交时返回 `chat.ErrConflict`，再断言 `errors.Is(err, chat.ErrConflict)`。试着把包装错误的 `%w` 换成 `%v`，观察断言如何变化。修复后运行 `go test -race ./internal/chat`。
