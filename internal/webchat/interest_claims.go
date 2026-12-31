package webchat

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Each English translation is a fixed, deliberately narrow proposition.
// All patterns have to match one complete source sentence, so a model cannot
// add numbers, dates, product names or other unsupported details.
type interestClaim struct {
	id, chinese, action string
	patterns            []*regexp.Regexp
}

func claimPatterns(parts ...string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, s := range parts {
		out = append(out, regexp.MustCompile(`(?i)`+s))
	}
	return out
}

var interestClaims = []interestClaim{
	{"code_review_agent", "项目使用具备工具调用能力的智能体分析 Git 差异并生成审查意见", "可用合成差异验证审查结果", claimPatterns(`\breads? git diffs?\b`, `\bagent\b`, `\btool[- ]use\b`, `\breview comments?\b`)},
	{"session_resume", "项目提供浏览并恢复智能体会话的网页界面", "可在测试会话中检查恢复后的上下文", claimPatterns(`\b(agent|agents)\b`, `\bbrowse\b`, `\bresume\b`, `\b(conversations|sessions)\b`)},
	{"resume_checkpoint", "文章称智能体可从检查点恢复任务", "可在测试任务中模拟中断并检查恢复步骤", claimPatterns(`\b(agent|agents|agentic)\b`, `\b(resume|resumes|resuming|restart|restarts|restore|restores)\b`, `\b(checkpoint|checkpoints)\b`)},
	{"progress_file", "文章称智能体使用进度文件记录任务状态", "可在测试任务中记录进度并检查恢复步骤", claimPatterns(`\b(agent|agents|agentic)\b`, `\b(progress|status)\b`, `\b(file|files)\b`, `\b(write|writes|record|records|track|tracks|save|saves|use|uses)\b`)},
	{"context_compaction", "文章讨论压缩智能体上下文", "可比较压缩前后的约束保留情况", claimPatterns(`\b(agent|agents|agentic)\b`, `\bcontext\b`, `\b(compact|compacts|compaction|compress|compresses|compression)\b`)},
	{"tool_orchestration", "文章讨论智能体编排工具调用", "可模拟工具失败并检查任务恢复", claimPatterns(`\b(agent|agents|agentic)\b`, `\b(orchestrat\w*|coordinat\w*)\b`, `\btools?\b`)},
	{"agent_benchmark", "文章给出了智能体基准测试的量化结果", "可先核对评测任务和对照版本", claimPatterns(`\b(agent|agents|agentic)\b`, `\b(benchmark|benchmarks)\b`, `\b(achieved|scored|scores?|results?)\b`, `[0-9]+(?:\.[0-9]+)?\s*%`)},
}

var interestUncertainClaim = regexp.MustCompile(`(?i)\b(?:no|not|never|cannot|can't|can.t|could|couldn.t|might|may|would|wouldn.t|should|shouldn.t|must|mustn.t|will|ain.t|future|planned|propose[sd]?|proposal|wish|hypothetical|fail(?:s|ed|ing)?|lack(?:s|ed|ing)?|unable|without|doesn.t|don.t|isn.t|aren.t|won.t|didn.t|hasn.t|haven.t|unavailable|unless|instead|yet to|not yet|refuse[sd]?|refusing|reject(?:s|ed|ing)?|impossible|unlikely|unclear|unknown|expected|expecting|going to|gonna|upcoming|eventually|soon|later|roadmap|tentative|maybe|perhaps|possibly|potentially|aims? to|intends? to|plans? to|seeks? to|needs? to)\b`)
var interestCodeReview = regexp.MustCompile(`(?i)code review`)
var interestAgentWebUI = regexp.MustCompile(`(?i)(web (ui|interface).*agent|agent.*web (ui|interface))`)

type interestSentence struct {
	text     string
	complete bool
}

// Sentence boundaries are terminal punctuation or a bare newline. A newline
// after punctuation is consumed as whitespace, while a newline without
// punctuation starts a new fragment that is only complete if it later ends
// with terminal punctuation. This keeps cross-line qualifiers attached to the
// claim they modify instead of letting a truncated quote look affirmative.
func interestSentenceList(body string) []interestSentence {
	var out []interestSentence
	start := 0
	flush := func(end int, complete bool) {
		if s := strings.TrimSpace(body[start:end]); s != "" {
			out = append(out, interestSentence{text: s, complete: complete})
		}
	}
	for i := 0; i < len(body); {
		r, size := utf8.DecodeRuneInString(body[i:])
		boundary, complete, end := false, false, i
		if r == '\n' {
			boundary = true
		} else if r == '.' || r == '!' || r == '?' {
			j := i + size
			for j < len(body) {
				q, qs := utf8.DecodeRuneInString(body[j:])
				if !strings.ContainsRune("\"'”’)]}»", q) {
					break
				}
				j += qs
			}
			if j >= len(body) || unicode.IsSpace(rune(body[j])) {
				boundary, complete, end = true, true, j
			}
		}
		if !boundary {
			i += size
			continue
		}
		flush(end, complete)
		next := end
		for next < len(body) {
			rr, rs := utf8.DecodeRuneInString(body[next:])
			if !unicode.IsSpace(rr) {
				break
			}
			next += rs
		}
		start, i = next, next
	}
	flush(len(body), false)
	return out
}

func interestFirstEnglishSentence(v string) string {
	for _, sentence := range interestSentenceList(v) {
		return sentence.text
	}
	return ""
}

func interestCanonicalClaimText(v string) string {
	v = strings.TrimSpace(v)
	if n := len(v); n > 0 {
		if r, size := utf8.DecodeLastRuneInString(v); r == '.' || r == '!' || r == '?' {
			v = strings.TrimSpace(v[:n-size])
		}
	}
	return strings.Join(strings.Fields(v), " ")
}

func interestClaimContextSafe(sentences []interestSentence, index int) bool {
	lo := max(0, index-1)
	hi := min(len(sentences), index+2)
	for i := lo; i < hi; i++ {
		if interestUncertainClaim.MatchString(sentences[i].text) {
			return false
		}
	}
	return true
}

func interestClaimSentenceMatches(c interestClaim, evidence, body string) bool {
	if c.id == "code_review_agent" && !interestCodeReview.MatchString(clipRunes(body, 300)) {
		return false
	}
	if c.id == "session_resume" && !interestAgentWebUI.MatchString(clipRunes(body, 250)) {
		return false
	}
	for _, p := range c.patterns {
		if !p.MatchString(evidence) {
			return false
		}
	}
	return true
}

func checkedInterestClaim(id, evidence, body string) (interestClaim, bool) {
	evidence = strings.TrimSpace(evidence)
	if len([]rune(evidence)) < 15 || len([]rune(evidence)) > 220 ||
		strings.ContainsAny(evidence, "?？") || strings.Contains(evidence, "…") || strings.Contains(evidence, "...") ||
		!strings.Contains(body, evidence) || unsafeInterest(evidence) || unsafeInterest(body) ||
		interestUncertainClaim.MatchString(evidence) {
		return interestClaim{}, false
	}
	want := interestCanonicalClaimText(evidence)
	sentences := interestSentenceList(body)
	for i, sentence := range sentences {
		if !sentence.complete || interestCanonicalClaimText(sentence.text) != want || !interestClaimContextSafe(sentences, i) {
			continue
		}
		for _, c := range interestClaims {
			if c.id == id && interestClaimSentenceMatches(c, evidence, body) {
				return c, true
			}
		}
	}
	return interestClaim{}, false
}

func ruleInterestClaim(body string) (interestClaim, string, bool) {
	sentences := interestSentenceList(body)
	bodyUnsafe := unsafeInterest(body)
	for i, sentence := range sentences {
		if !sentence.complete || !interestClaimContextSafe(sentences, i) {
			continue
		}
		evidence := sentence.text
		if len([]rune(evidence)) < 15 || len([]rune(evidence)) > 220 ||
			strings.ContainsAny(evidence, "?？") || strings.Contains(evidence, "…") || strings.Contains(evidence, "...") ||
			unsafeInterest(evidence) || bodyUnsafe {
			continue
		}
		for _, c := range interestClaims {
			if interestClaimSentenceMatches(c, evidence, body) {
				return c, evidence, true
			}
		}
	}
	return interestClaim{}, "", false
}
