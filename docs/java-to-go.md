# 从 Java 读懂 personal-agent

第一次读 Go，建议从自己熟悉的调用链开始。运行 `go run ./cmd/personal-agent`，先输 `/search 26GB EOF`，再输入普通问题。前者只经过知识库模块，后者才会进入模型适配器。

## 1. main 就是手写的装配入口

看 [main.go](../cmd/personal-agent/main.go)。Java 里你可能会给 Spring 提供几个 `@Bean`，这里直接把对象组装起来。

~~~go
app := cli.App{
    Index: knowledge.Index{File: path},
    Session: chat.Session{Model: chat.Codex{}},
    Out: os.Stdout,
}
~~~

- `:=` 在函数内声明变量并推断类型，接近 Java 的 `var`。给已有变量赋值用 `=`。
- `cli.App{...}` 是按字段名构造结构体。省略的字段取零值。`Session.history` 的零值是 nil 切片，可以直接 `append`。
- Go 用首字母大小写控制跨包可见性。`Session` 和 `Model` 会导出，`history` 只在 chat 包内可见。
- `go.mod` 给出模块路径和最低语言版本。`internal` 目录限制其他目录树的代码导入这些包。

## 2. 接口由调用方定义

看 [session.go](../internal/chat/session.go)。如果用 Java 表达，核心依赖大致如下。

~~~java
interface Model {
    String complete(Request request) throws Exception;
}
final class Codex implements Model {
    // 实现 complete
}
~~~

Go 写法如下。

~~~go
type Model interface {
    Complete(context.Context, Request) (string, error)
}
~~~

[Codex 适配器](../internal/chat/codex.go) 提供同名同签名的方法，编译器就能检查它是否满足接口。没有 `implements`。测试里的 `recorder` 也能替代它。打开 [cli_test.go](../internal/cli/cli_test.go)，看测试如何断言普通消息没有携带知识库片段。

## 3. 接收者为什么有时带星号

~~~go
// 临时模式的简化示例。完整实现还会处理数据库会话。
func (s *Session) Reset(ctx context.Context) error {
    s.history = nil
    return nil
}
~~~

`s` 类似显式命名的 `this`。Go 调用时传值。`*Session` 表明传入的是指向会话的指针，重置会影响原对象。如果改成 `(s Session)`，赋值只改变副本的切片头，调用者仍然持有原来的历史。

[检索代码](../internal/knowledge/index.go) 的 `(i Index)` 是值接收者。读取文件只需一个路径，复制该结构体即可。值复制不会自动深拷贝切片、map 或指针指向的内容。

**动手练习**　把 Reset 暂时改成值接收者，执行 `go test ./internal/chat -run TestSessionHistory`，看最后一条断言为什么失败。改回指针接收者再跑一次。

## 4. 错误返回和资源关闭

~~~go
f, err := os.Open(i.File)
if err != nil {
    return nil, fmt.Errorf("打开索引失败：%w", err)
}
defer f.Close()
~~~

Java 的 try-with-resources 会在离开作用域时关闭资源。Go 的 `defer` 在当前函数返回时执行，多条按后进先出顺序执行。循环内反复打开文件时，最好把单次处理提取成函数。`%w` 保留错误链，便于用 `errors.Is` 或 `errors.As` 判断具体原因。

## 5. 看一次搜索如何完成

`Load` 用 `bufio.Scanner` 逐行读 JSONL，类似 BufferedReader 配合 Jackson。结构体字段上的 `json:"id"` 对应 `@JsonProperty("id")`。用 `map[string]bool` 记录已经出现的 ID，重复就返回错误并拒绝这一批数据。

`Search` 先按匹配词数排序，再比较标题、摘要、正文的加权分，最后比较日期。`[]Hit` 是切片，类似一个带长度和容量的数组视图。`append` 可能换底层数组，因此写成 `hits = append(hits, h)`。

字符串按字节索引。中文片段在截取前转成 `[]rune`，避免切断 UTF-8 编码。rune 表示 Unicode 码点，并不一定等于用户看到的一个完整表情。

## 6. 超时、取消和会话状态

[cli.go](../internal/cli/cli.go) 中每次模型请求通过 `context.WithTimeout` 创建带期限的上下文。`defer cancel()` 会释放相关资源。模型适配器再用 `exec.CommandContext` 启动 Codex。仅仅传递 Context 不会强制任意代码停止，下游必须主动检查或调用支持 Context 的 API。

这和 Java 里只给 `CompletableFuture.get` 设置等待超时有区别。此处子进程也接收了取消机制。超时或异常时 `Reply` 提前返回，只有成功的普通问答才进入历史。

CLI 串行处理消息，当前 Session 没有并发保护。后续接入微信时，先按会话隔离状态，再让同一会话串行、不同会话并发。不要直接让所有 goroutine 共用一个 Session。

## 继续学习

现在已有 `/history` 和 PostgreSQL 会话持久化。打开 [第二课](session-postgres.md)，对照 Spring 的连接池和事务管理，理解为什么模型调用要放在数据库事务之外。
