package webchat

import (
	"strings"
	"testing"

	"personal-agent/internal/chat"
)

func TestScoreRecallRanksAndSkipsWindow(t *testing.T) {
	question := "上次 java 面试准备到哪了"
	items := []recallHit{
		{Conversation: "c1", Revision: 30, Question: "java 面试安排", Answer: "已建好七天复习计划"},
		{Conversation: "c2", Revision: 4, Question: "java 面试难点", Answer: "卡在并发那块"},
		{Conversation: "c1", Revision: 26, Question: "java 面试准备进度", Answer: "七天计划进行到第3天"},
		{Conversation: "c1", Revision: 28, Question: "无关的晚饭", Answer: "吃面"},
	}
	// floor=27 keeps only revisions <=27 of c1 in scope; c2 has no window.
	hits := scoreRecall(memoryTerms(question), "c1", 27, items)
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %d: %+v", len(hits), hits)
	}
	for _, h := range hits {
		if h.Conversation == "c1" && h.Revision > 27 {
			t.Fatalf("window turn leaked into recall: %+v", h)
		}
	}
	if hits[0].Conversation != "c1" || hits[0].Revision != 26 {
		t.Fatalf("expected strongest hit first, got %+v", hits[0])
	}
	if hits[1].Conversation != "c2" {
		t.Fatalf("expected c2 second, got %+v", hits[1])
	}
}

func TestScoreRecallNoTerms(t *testing.T) {
	if hits := scoreRecall(memoryTerms(""), "c", 0, []recallHit{{Question: "x", Answer: "y"}}); hits != nil {
		t.Fatal("empty question should not recall")
	}
}

func TestRecallBlockBoundsAndLabels(t *testing.T) {
	hits := []recallHit{
		{Question: strings.Repeat("问", 500), Answer: strings.Repeat("答", 900)},
		{Question: "第二个", Answer: "第二个方案"},
	}
	block := recallBlock(hits)
	if !strings.Contains(block, "仅作背景参考") || !strings.Contains(block, "1. 用户：") {
		t.Fatalf("block missing header or numbering: %.120s", block)
	}
	if len([]rune(block)) > 6*1024+10 {
		t.Fatal("block exceeds bound")
	}
}

func TestWithExtrasInsertsAfterSystemPrefix(t *testing.T) {
	base := []message{
		{Role: "system", Content: "prompt"},
		{Role: "system", Content: memoryPrompt([]string{"memory"})},
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "yo"},
		{Role: "user", Content: "now"},
	}
	out := withExtras(base, []string{"extra-a", "extra-b"})
	if len(out) != 5 || out[0].Content != "prompt" || !chat.IsWebchatMemoryContext(out[1].Content) ||
		!strings.Contains(out[1].Content, "memory\n- extra-a\n- extra-b") || out[2].Content != "hi" {
		t.Fatalf("invalid merged context: %+v", out)
	}
	plain := withExtras([]message{{Role: "system", Content: "p"}, {Role: "user", Content: "q"}}, []string{strings.Repeat("面试", 2000), "active job"})
	if !chat.IsWebchatMemoryContext(plain[1].Content) || !strings.Contains(plain[1].Content, "active job") || plain[2].Content != "q" {
		t.Fatalf("single-system insertion wrong: %+v", plain)
	}
	if got := withExtras(plain, nil); len(got) != 3 {
		t.Fatal("nil extras should be a no-op")
	}
}

func TestSummaryMessagesFiltersSensitiveAndBounds(t *testing.T) {
	batch := []turn{
		{Revision: 1, Question: "我的密码是 hunter2", Answer: "好的"},
		{Revision: 2, Question: "面试在周五", Answer: "记住了，周五下午三点"},
		{Revision: 3, Question: "继续准备", Answer: "下一步做模拟面试"},
	}
	msgs := summaryMessages("旧摘要", batch)
	var sawOld, sawFiltered bool
	for _, m := range msgs {
		if strings.Contains(m.Content, "旧摘要") {
			sawOld = true
		}
		if strings.Contains(m.Content, "hunter2") {
			sawFiltered = true
		}
	}
	if !sawOld {
		t.Fatal("previous summary missing")
	}
	if sawFiltered {
		t.Fatal("sensitive turn reached the model")
	}
	if msgs[len(msgs)-1].Role != "user" || !strings.Contains(msgs[len(msgs)-1].Content, "摘要") {
		t.Fatal("missing closing instruction")
	}
}

func TestContextBatchFitsRelayWindow(t *testing.T) {
	batch := make([]turn, 40)
	for i := range batch {
		batch[i] = turn{Question: "早期话题", Answer: "背景资料"}
	}
	batch[len(batch)-1].Answer = "最近的工作"
	msgs := summaryMessages("", batch)
	if len(msgs) != 42 || msgs[0].Role != "system" || msgs[40].Content != "最近的工作" {
		t.Fatalf("expected the newest 20 pairs and summary request, got %d messages", len(msgs))
	}
	for i, m := range msgs[1:] {
		if m.Role != []string{"user", "assistant"}[i%2] {
			t.Fatal("invalid role sequence", i, m.Role)
		}
	}
}
