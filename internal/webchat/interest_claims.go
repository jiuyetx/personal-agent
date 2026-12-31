package webchat

import (
	"regexp"
	"strings"
)

// Each English translation is a fixed, deliberately narrow proposition.
// All patterns have to match one source sentence, so a model cannot add
// numbers, dates, product names or other unsupported details.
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

var interestUncertainClaim = regexp.MustCompile(`(?i)\b(no|not|never|cannot|can.t|could|might|may|would|should|will|future|planned|proposed|wish|hypothetical|fail(?:s|ed|ing)?|lack(?:s|ed|ing)?|unable|without|doesn.t|don.t|isn.t|aren.t|won.t|didn.t|hasn.t|haven.t|unavailable|unless|instead)\b`)
var interestEnglishSentences = regexp.MustCompile(`(?:[.!]\s+|\n+)`)
var interestCodeReview = regexp.MustCompile(`(?i)code review`)
var interestAgentWebUI = regexp.MustCompile(`(?i)(web (ui|interface).*agent|agent.*web (ui|interface))`)

func checkedInterestClaim(id, evidence, body string) (interestClaim, bool) {
	if len([]rune(evidence)) < 15 || len([]rune(evidence)) > 220 || !strings.Contains(body, evidence) || unsafeInterest(evidence) || interestUncertainClaim.MatchString(evidence) || strings.ContainsAny(evidence, "?？") {
		return interestClaim{}, false
	}
	for _, c := range interestClaims {
		if c.id != id {
			continue
		}
		if c.id == "code_review_agent" && !interestCodeReview.MatchString(clipRunes(body, 300)) {
			return interestClaim{}, false
		}
		if c.id == "session_resume" && !interestAgentWebUI.MatchString(clipRunes(body, 250)) {
			return interestClaim{}, false
		}
		for _, p := range c.patterns {
			if !p.MatchString(evidence) {
				return interestClaim{}, false
			}
		}
		wholeSentence := false
		for _, sentence := range interestEnglishSentences.Split(body, -1) {
			if strings.TrimSpace(sentence) == evidence {
				// A trailing fragment is not a complete source sentence.
				if strings.HasSuffix(evidence, ".") || strings.HasSuffix(evidence, "!") {
					wholeSentence = true
				}
				for from := 0; from < len(body); {
					i := strings.Index(body[from:], evidence)
					if i < 0 {
						break
					}
					end := from + i + len(evidence)
					if end < len(body) && strings.ContainsRune(".!\n", rune(body[end])) {
						wholeSentence = true
						break
					}
					from = end
				}
				break
			}
		}
		if !wholeSentence {
			return interestClaim{}, false
		}
		return c, true
	}
	return interestClaim{}, false
}
func ruleInterestClaim(body string) (interestClaim, string, bool) {
	for _, sentence := range interestEnglishSentences.Split(body, -1) {
		sentence = strings.TrimSpace(sentence)
		for _, c := range interestClaims {
			if claim, ok := checkedInterestClaim(c.id, sentence, body); ok {
				return claim, sentence, true
			}
		}
	}
	return interestClaim{}, "", false
}
