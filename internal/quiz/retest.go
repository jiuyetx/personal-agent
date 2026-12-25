package quiz

import "strings"

// Alternates share the original question's skill and have independent keys.
// Keep the ordinary quiz rotation independent of the retest bank.
var alternates = map[string]Question{
	"go-cancel": {
		Key: "retest-go-cancel", Topic: "go", Prompt: "下游停止接收结果时，worker 仍阻塞在发送。应怎样让取消信号也能唤醒它？",
		Options: []string{"让发送和取消信号参与同一个 select", "发送后再检查 ctx.Err()", "重试启动更多 worker", "将超时设为零"}, Correct: "A",
		Explanation: "阻塞发送必须能与接收取消信号竞争。发送结束后检查已经太迟。",
	},
	"go-context": {
		Key: "retest-go-context", Topic: "go", Prompt: "给已有 context 的 HTTP 调用设 2 秒超时，且函数可能提前返回。哪套做法能让下游取消并及时释放计时资源？",
		Options: []string{"只用 time.Sleep", "派生超时 context 并传给请求，完成时调用 cancel", "换成 context.Background", "取消只交给上游处理"}, Correct: "B",
		Explanation: "派生上下文保留父级取消传播，绑定到下游请求，主动 cancel 释放资源。",
	},
	"java-happens-before": {
		Key: "retest-java-happens-before", Topic: "java", Prompt: "两个线程都会执行 volatile 计数器的 value = value + 1。哪个改动可以保住每一次增加？",
		Options: []string{"再次读取 volatile", "把写入放进 finally", "用 AtomicInteger.incrementAndGet", "增加一条日志"}, Correct: "C",
		Explanation: "复合更新需要原子读改写。volatile 保证可见性与有序性。",
	},
	"postgres-outbox": {
		Key: "retest-postgres-outbox", Topic: "postgres", Prompt: "订单事务提交后进程立刻退出。怎样保证发布进程恢复后仍能找到待发事件？",
		Options: []string{"提交后写进程变量", "成功回调里追加日志", "让消费者猜测未发送事件", "订单行和发件箱行同事务提交"}, Correct: "D",
		Explanation: "同事务提交后，重启的发布器可以继续读发件箱。",
	},
	"postgres-idempotency": {
		Key: "retest-postgres-idempotency", Topic: "postgres", Prompt: "重投消息可能由两个实例同时处理。哪种操作保证消息只更新一次余额，且失败后可重试？",
		Options: []string{"事务内用消息唯一键抢占，再更新余额，失败全部回滚", "先查再在另一事务更新", "用本地 set 去重", "先提交去重记录，再更新余额"}, Correct: "A",
		Explanation: "唯一键串行化抢占，同一个事务提交或回滚收据和业务更新。",
	},
	"rag-evidence": {
		Key: "retest-rag-evidence", Topic: "rag", Prompt: "正确文档已召回，但提示词只有章节标题。定位无依据答案时，应该先核查什么？",
		Options: []string{"向量维度", "模型实际收到的片段是否有答案证据", "增加生成随机性", "索引文档总数"}, Correct: "B",
		Explanation: "召回文档只是第一步，实际传给生成模型的片段需要覆盖证据。",
	},
}

func Followup(base Question) (Question, bool) {
	if base.Version != "1" {
		return Question{}, false
	}
	if base.Topic == "go" {
		switch base.Key {
		case capacityQuestion.Key:
			return capacityRetest, true
		case capacityRetest.Key:
			return capacityQuestion, true
		}
	}
	if next, ok := alternates[base.Key]; ok && next.Topic == base.Topic {
		next.Version, next.RuleVersion = "1", ChoiceV1
		return next, true
	}
	for _, q := range bank {
		if alt := alternates[q.Key]; alt.Key == base.Key && alt.Topic == base.Topic {
			return q, true
		}
	}
	return Question{}, false
}

// PairedSkill checks the issued keys and versions in both directions.
// The label is trusted bank metadata, never text from a submitted answer.
func PairedSkill(before, after Judgment) (string, bool) {
	next, ok := Followup(Question{Key: before.Key, Topic: before.Topic, Version: before.Version})
	if !ok || next.Key != after.Key || next.Version != after.Version || next.Topic != after.Topic {
		return "", false
	}
	name, ok := skillNames[strings.TrimPrefix(before.Key, "retest-")]
	return name, ok
}

var skillNames = map[string]string{
	"go-cancel":            "Go 通道发送与取消",
	"go-context":           "Go 请求超时与资源释放",
	"go-capacity":          "Go 有界队列容量判断",
	"java-happens-before":  "Java 可见性与原子性",
	"postgres-outbox":      "PostgreSQL 事务发件箱",
	"postgres-idempotency": "PostgreSQL 事务与幂等",
	"rag-evidence":         "RAG 输入证据完整性",
}
