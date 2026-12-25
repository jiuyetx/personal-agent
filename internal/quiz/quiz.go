// Package quiz contains versioned questions and deterministic scoring rules.
package quiz

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

type Decision string

const (
	Pass    Decision = "pass"
	Fail    Decision = "fail"
	Pending Decision = "pending"
)

var ErrNotFound = errors.New("当前项目找不到该题")
var ErrAnswered = errors.New("该题已提交答卷")
var ErrRule = errors.New("该题的评分规则暂不可用")

type Criterion struct {
	Label   string
	Aliases []string
}

type Question struct {
	OriginalID                       string `json:",omitempty"`
	Key, Topic, Version, RuleVersion string
	Prompt                           string
	Options                          []string
	Correct                          string
	Explanation                      string
	Criteria                         []Criterion
}

type Ticket struct {
	ID        string    `json:"question_id"`
	Topic     string    `json:"topic"`
	Spec      Question  `json:"spec"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Evidence struct {
	Criterion string
	Matched   bool
	Detail    string
}

type Grade struct {
	Status      Decision `json:"status"`
	Confidence  string   `json:"confidence"`
	RuleVersion string   `json:"rule_version"`
	Points, Max int
	Evidence    []Evidence
}

type Attempt struct {
	Answer      string    `json:"answer"`
	Grade       Grade     `json:"grade"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type Review struct {
	Decision   Decision  `json:"decision"`
	Reason     string    `json:"reason"`
	ReviewedAt time.Time `json:"reviewed_at"`
}

type Record struct {
	Ticket
	Attempt *Attempt
	Review  *Review
}

// Judgment supplies only grading and pairing metadata for a report.
type Judgment struct {
	Decision                        Decision
	Topic, Key, Version, OriginalID string
	SubmittedAt                     time.Time
}

type Entry struct {
	ID, Topic   string
	Decision    Decision
	Reviewed    bool
	SubmittedAt time.Time
}

// NormalizeTopic accepts the question bank's identifiers and common names.
func NormalizeTopic(topic string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(topic))
	switch s {
	case "":
		return "", true
	case "go", "golang", "go并发", "go 并发":
		return "go", true
	case "java", "java并发", "java 并发":
		return "java", true
	case "postgres", "postgresql", "pgsql", "事务", "数据库":
		return "postgres", true
	case "rag", "检索", "知识库":
		return "rag", true
	}
	return "", false
}

const ChoiceV1 = "choice-v1"
const RubricV1 = "rubric-v1"

var bank = []Question{
	{Key: "go-cancel", Topic: "go", Version: "1", RuleVersion: ChoiceV1,
		Prompt:  "Go 服务里的请求被取消。一个 goroutine 正在等待向 channel 发送结果。哪种做法能让它及时退出？",
		Options: []string{"只增加 channel 缓冲", "用 select 同时等待发送与 ctx.Done()", "关闭任意共享 channel", "等待 Go 运行时回收 goroutine"},
		Correct: "B", Explanation: "取消需要协作。用 select 同时等待发送和 ctx.Done()，避免下游离开后发送一直阻塞。"},
	{Key: "go-context", Topic: "go", Version: "1", RuleVersion: RubricV1,
		Prompt: "用两三句话说明如何给一个 Go HTTP 请求设置可取消的超时，以及派生上下文后如何释放资源。",
		Criteria: []Criterion{
			{Label: "从父 context 派生带截止时间的子上下文", Aliases: []string{"withtimeout", "withdeadline", "子上下文"}},
			{Label: "下游监听取消信号", Aliases: []string{"ctx.done", "context.done", "取消信号"}},
			{Label: "任务结束调用 cancel 释放资源", Aliases: []string{"defer cancel", "调用cancel", "调用 cancel"}},
		}},
	{Key: "java-happens-before", Topic: "java", Version: "1", RuleVersion: ChoiceV1,
		Prompt:  "Java 中用 volatile 修饰一个 int，多个线程对它执行 count++。为什么仍可能丢失更新？",
		Options: []string{"volatile 不保证可见性", "volatile 只在单线程生效", "count++ 包含读、加、写多个动作", "volatile 会让每次加法执行两次"},
		Correct: "C", Explanation: "volatile 提供可见性与有序性语义，count++ 的读改写仍非原子操作。"},
	{Key: "postgres-outbox", Topic: "postgres", Version: "1", RuleVersion: ChoiceV1,
		Prompt:  "服务要确保数据库业务变更和一条待发送消息一起落地。应该怎样组织写入？",
		Options: []string{"在同一个数据库事务内写业务行与发件箱行", "先发消息再写数据库", "先分别提交两个事务，再忽略第二次失败", "只用进程内 map 记录消息"},
		Correct: "A", Explanation: "事务提交后两行同时可见。发送端独立重试，消费端仍需按稳定键去重。"},
	{Key: "postgres-idempotency", Topic: "postgres", Version: "1", RuleVersion: RubricV1,
		Prompt: "同一条消息可能重复投递。请说明如何用 PostgreSQL 把去重与实际业务写入绑定，并处理提交失败。",
		Criteria: []Criterion{
			{Label: "使用稳定消息编号作为幂等键", Aliases: []string{"幂等键", "消息编号", "message_id"}},
			{Label: "用数据库唯一约束抢占处理权", Aliases: []string{"唯一约束", "唯一索引", "主键"}},
			{Label: "在同一事务内登记与写入，失败一起回滚", Aliases: []string{"同一事务", "一起回滚", "原子提交"}},
		}},
	{Key: "rag-evidence", Topic: "rag", Version: "1", RuleVersion: ChoiceV1,
		Prompt:  "相关笔记已经进入 Top 3，但回答仍错。下一步最有针对性的检查是什么？",
		Options: []string{"直接扩大所有候选范围", "立即换更大的模型", "删除笔记标题", "检查交给模型的片段是否包含回答需要的证据"},
		Correct: "D", Explanation: "文档入选和证据充分是两道独立的检查。先验证实际传入的片段和引用。"},
}

func Pick(topic string, issued int64) (Question, bool) {
	var pool []Question
	for _, q := range bank {
		if topic == "" || q.Topic == topic {
			pool = append(pool, q)
		}
	}
	if len(pool) == 0 || issued < 0 {
		return Question{}, false
	}
	return pool[issued%int64(len(pool))], true
}

type Grader interface {
	Score(Question, string) (Grade, error)
}

type VersionedGrader struct{}

func (VersionedGrader) Score(q Question, answer string) (Grade, error) {
	g := Grade{Status: Pending, Confidence: "low", RuleVersion: q.RuleVersion}
	switch q.RuleVersion {
	case CapacityV1:
		return scoreCapacity(q, answer)
	case ChoiceV1:
		g.Max = 1
		input := strings.ToUpper(strings.TrimSpace(answer))
		for _, prefix := range []string{"答案是", "我选", "选择", "选"} {
			if next, ok := strings.CutPrefix(input, prefix); ok {
				input = strings.TrimSpace(next)
				break
			}
		}
		input = strings.TrimRight(input, ".。!！")
		if len(input) != 1 || input[0] < 'A' || int(input[0]-'A') >= len(q.Options) {
			g.Evidence = []Evidence{{Criterion: "选项格式", Detail: "未识别为单个明确选项，请人工复核。"}}
			return g, nil
		}
		matched := input == q.Correct
		g.Status, g.Confidence = Fail, "high"
		if matched {
			g.Points, g.Status = 1, Pass
		}
		g.Evidence = []Evidence{{Criterion: "单选", Matched: matched, Detail: fmt.Sprintf("提交 %s，标准答案 %s。%s", input, q.Correct, q.Explanation)}}
	case RubricV1:
		g.Max = len(q.Criteria)
		text := strings.ToLower(answer)
		for _, c := range q.Criteria {
			e := Evidence{Criterion: c.Label, Detail: "未匹配评分点的关键词。"}
			for _, alias := range c.Aliases {
				if strings.Contains(text, alias) {
					e.Matched = true
					e.Detail = "匹配关键词「" + alias + "」，需判断语义是否正确。"
					g.Points++
					break
				}
			}
			g.Evidence = append(g.Evidence, e)
		}
	default:
		return Grade{}, ErrRule
	}
	return g, nil
}

func Status(status Decision) string {
	switch status {
	case Pass:
		return "通过"
	case Fail:
		return "未通过"
	default:
		return "待人工复核"
	}
}

func (r Record) Decision() Decision {
	if r.Review != nil {
		return r.Review.Decision
	}
	if r.Attempt != nil {
		return r.Attempt.Grade.Status
	}
	return Pending
}

func (t Ticket) Display() string {
	var b strings.Builder
	fmt.Fprintf(&b, "测验 %s · %s\n%s\n", t.ID, t.Topic, t.Spec.Prompt)
	for i, option := range t.Spec.Options {
		fmt.Fprintf(&b, "%c. %s\n", 'A'+i, option)
	}
	fmt.Fprintf(&b, "用 /answer %s 答案 提交。", t.ID)
	if t.ExpiresAt.Sub(t.IssuedAt) < 24*time.Hour {
		fmt.Fprintf(&b, "请在北京时间 %s 前作答。", t.ExpiresAt.In(time.FixedZone("CST", 8*3600)).Format("01-02 15:04"))
	} else {
		b.WriteString("24 小时内可作答。")
	}
	return b.String()
}

func (r Record) Feedback(showAnswer bool) string {
	var out strings.Builder
	fmt.Fprintf(&out, "测验 %s · %s\n题目版本 %s · 规则 %s\n", r.ID, r.Topic, r.Spec.Key+"@"+r.Spec.Version, r.Spec.RuleVersion)
	if r.Attempt == nil {
		return out.String() + "尚未提交答卷。"
	}
	g := r.Attempt.Grade
	confidence := "低置信"
	if g.Confidence == "high" {
		confidence = "高置信"
	}
	fmt.Fprintf(&out, "结果 %s · 自动评分%s · 匹配 %d/%d\n", Status(r.Decision()), confidence, g.Points, g.Max)
	if showAnswer {
		fmt.Fprintf(&out, "题目 %s\n答卷 %s\n", r.Spec.Prompt, r.Attempt.Answer)
	}
	if r.Review != nil {
		fmt.Fprintf(&out, "本人复核 %s · %s\n原自动判定 %s\n", Status(r.Review.Decision), r.Review.Reason, Status(g.Status))
	}
	for _, e := range g.Evidence {
		fmt.Fprintf(&out, "- %s。%s\n", e.Criterion, e.Detail)
	}
	fmt.Fprintf(&out, "复核 /quiz review %s\n纠错 /quiz correct %s pass|fail 理由", r.ID, r.ID)
	if r.Decision() != Pass {
		fmt.Fprintf(&out, "\n查复习笔记 /quiz explain %s", r.ID)
	}
	return out.String()
}
