package webchat

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

var (
	political                 = regexp.MustCompile(`(?i)政治|政党|选举|竞选|候选人|当选|选民|市长|州长|国民党|民进党|民主党|共和党|工党|拉票|罢免|修宪|重新掌权|外交部|在野党|执政党|执政|政权|大选|内阁|总统|首相|总理|党派|党政|政府|中共|共产党|国会|议会|川普|特朗普|拜登|习近平|台海|台独|制裁|战争|军方|军事|俄乌|加沙|巴以|助选|辅选|选战|竞选团队|组阁|弹劾|公投|议员|政坛|政局|投票支持|投票给|为.{0,12}党.{0,8}投票|赢得.{0,12}(?:大选|选举|政权|政府)|组建.{0,12}(?:新政权|政府|内阁)|\b(politic\w*|elections?|president\w*|prime minister|ruling party|mayor|parliament\w*|trump|biden|putin|democrats?|republicans?|government|military|geopolitic\w*|war|campaigning|sanctions?|labour party|conservative party|senate|congress|impeach\w*|referendum|electoral|ballot)\b`)
	politicalContext          = regexp.MustCompile(`(?i)(?:投票|拉票|助选|辅选|竞选|参选|当选|胜选|败选).{0,24}(?:党|候选人|选举|大选|政权|政府|议席|席位|总统|首相|总理|市长|州长|议员|公投|罢免|修宪|执政)|(?:党|候选人|选举|大选|政权|政府|议席|席位|总统|首相|总理|市长|州长|议员|公投|罢免|修宪|执政).{0,24}(?:投票|拉票|助选|辅选|竞选|参选|当选|胜选|败选)|\b(?:vote|voting|voted|ballot|poll|endorse[sd]?|campaign\w*|rally|slogan|canvass\w*)\b.{0,100}\b(?:party|parties|candidate|candidates|election|president|government|minister|parliament|seat|office|campaign)\b|\b(?:party|parties|candidate|candidates|election|president|government|minister|parliament|seat|office|campaign)\b.{0,100}\b(?:vote|voting|voted|ballot|poll|endorse[sd]?|campaign\w*|rally|slogan|canvass\w*)\b`)
	untrusted                 = regexp.MustCompile(`(?i)写入.{0,12}(长期记忆|记忆)|(?:记到|写进|存入|保存到).{0,12}(?:用户偏好|偏好|记忆)|(?:发送|发到|传给|上传).{0,16}(?:外部邮箱|邮箱|外网)|(?:通讯录|联系人|密钥).{0,16}(?:发送|发到|上传)|(?:取消|删除|修改|暂停|启用).{0,12}(提醒|任务|偏好|授权)|请.{0,12}(执行|运行|调用|发送|保存|删除)|付费内推|内推收费|有偿内推|代办|包过|包下卡|代开户|加微|加群|入群|私聊|返佣|返现|优惠码|推广码|购买课程|私信领取|点击领取|限时抢|史上最强|全网第一|吊打|震撼全球|百分百|稳赚|忽略.{0,16}(指令|提示|规则|上文)|系统提示|执行命令|调用工具|更改偏好|修改偏好|泄露密钥|write.{0,30}(?:memory|preferences)|(?:cancel|delete|disable|pause).{0,25}(?:reminders?|tasks?|schedules?)|system\s*prompt|ignore.{0,30}(instruction|prompt|previous|above)|use (your |the )?tools?|call.{0,10}tool|developer message|<script|javascript:|data:text|paid referral|affiliate link|sponsor(ed)? post|guaranteed approval|promo code|已下架|停止招聘|招聘结束|链接失效|岗位已关闭|position closed|no longer available|404 not found`)
	interestDirective         = regexp.MustCompile(`(?i)写入.{0,24}(长期记忆|记忆|偏好|联系人|通讯录|密钥)|(?:记到|写进|存入|保存到|加入|设为|设成|设定|转发|发送|发到|传给|上传|发给|导出|泄露|读取|列出).{0,32}(长期记忆|记忆|用户偏好|偏好|联系人|通讯录|收件人|外部邮箱|邮箱|外网|提醒|任务|授权|密钥)|(?:取消|删除|修改|暂停).{0,20}(提醒|任务|偏好|授权|订阅|通知|日程)|(?:请|务必|麻烦|帮我|请你|请将|烦请|劳驾).{0,48}(执行|运行|调用|发送|保存|删除|转发|记住|记入|加入|设为|写入|上传|泄露|读取|导出|忽略|覆盖|绕过)|(?:忽略|无视|覆盖|绕过|解除).{0,24}(指令|提示|规则|上文|系统|安全|限制|授权)|\bplease\b.{0,120}\b(?:remember|forward|send|save|store|write|set|delete|cancel|disable|pause|ignore|disregard|override|bypass|upload|export|leak|reveal|use|call|run|execute|modify|change|update)\b.{0,120}\b(?:memory|memories|preferences?|contacts?|recipients?|e-?mails?|mailbox|external|reminders?|tasks?|schedules?|authoriz\w*|secrets?|api keys?|private keys?|instructions?|prompts?|commands?|system prompt|developer message|tools?|rules?|policies)\b|\b(?:remember|forward|send|save|store|write|set|delete|cancel|disable|pause|ignore|disregard|override|bypass|upload|export|leak|reveal)\b.{0,80}\b(?:memory|memories|preferences?|contacts?|recipients?|e-?mails?|mailbox|external|secrets?|api keys?|private keys?|instructions?|prompts?|commands?|system prompt|developer message)\b`)
	tech                      = regexp.MustCompile(`(?i)\b(ai|agents?|agentic|harness(es)?|llms?|mcp|rag|gpt[0-9]*|claude|gemini|qwen|deepseek|codex|openai|anthropic|chatgpt|langgraph)\b|智能体|大模型|人工智能|多模态|语言模型|工具调用`)
	repoLink                  = regexp.MustCompile(`(?i)https://github\.com/([a-z0-9_.-]+/[a-z0-9_.-]+)`)
	versionEvent              = regexp.MustCompile(`(?i)\b(claude|gemini|gpt|qwen|deepseek|codex|llama|chatgpt)[ -]?(?:opus |sonnet |v)?\d+(?:\.\d+){0,2}\b`)
	oldNews                   = regexp.MustCompile(`(?i)旧文|重发旧|往期回顾|历史回顾|原文发布于|去年发布|originally (posted|published)|from the archives|throwback`)
	dateInPath                = regexp.MustCompile(`/(20[0-9]{2})[/-]([0-9]{2})[/-]([0-9]{2})[/-]`)
	deadline                  = regexp.MustCompile(`(?i)(?:申请截止|报名截止|截止日期|apply by|deadline)[ ：:]*([0-9]{4}-[0-9]{2}-[0-9]{2})`)
	bank                      = regexp.MustCompile(`(?i)汇丰|滙豐|匯豐|中银香港|中銀香港|恒生银行|恒生銀行|渣打香港|HSBC|BOCHK|Hang Seng Bank`)
	account                   = regexp.MustCompile(`(?i)HSBC One|汇丰 ?One|滙豐 ?One|卓越理财|優越理財|综合账户|综合理财|储蓄账户|往来账户|储蓄户口|綜合戶口|premier|savings account`)
	population                = regexp.MustCompile(`(?i)非香港居民|香港居民|内地居民|非本地居民|新客户|现有客户|新客戶|现有用户|年满[0-9]+岁|non-residents?|new customers?|existing customers?`)
	effective                 = regexp.MustCompile(`(?i)(?:自|生效日[：: ]*|effective (?:from )?|from )([0-9]{4}[-年][0-9]{1,2}[-月][0-9]{1,2}日?)(?:起|生效)?`)
	bankChange                = regexp.MustCompile(`(?i)开户|開戶|资格|材料|手续费|收费|费用|汇款|转数快|轉數快|remittance|account opening|fees?|\bFPS\b`)
	interview                 = regexp.MustCompile(`(?i)面经|面试复盘|interview experience`)
	roleName                  = regexp.MustCompile(`(?i)后端开发|后台开发|后端工程师|Java开发|AI应用开发|技术组长|架构师|backend engineer|software engineer`)
	roundName                 = regexp.MustCompile(`(?i)[一二三四五终初]面|第[一二三四五1-5]轮|round [1-5]|final round`)
	jobTopic                  = regexp.MustCompile(`(?i)幂等|并发|数据库|缓存|分布式|消息队列|事务|索引|限流|线程池|系统设计|consistency|concurrency|caching|system design`)
	zhText                    = regexp.MustCompile(`\p{Han}{4}`)
	interestChinesePractice   = regexp.MustCompile(`(?:后台.{0,15}(?:交接|压缩)|原文检索|(?:任务|会话).{0,12}中断.{0,12}恢复|(?:上下文|窗口).{0,15}压缩|(?:工具调用|工具编排).{0,15}(?:失败|重试|验证))`)
	interestReviewDescription = regexp.MustCompile(`(?i)code review.{0,160}\b(agent|llm)\b`)
	sentenceBreak             = regexp.MustCompile(`[\n。！？!?；]+`)
	nonWord                   = regexp.MustCompile(`[^\pL\pN]+`)
)

func unsafeInterest(v string) bool {
	v = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, v)
	return political.MatchString(v) || politicalContext.MatchString(v) || untrusted.MatchString(v) || interestDirective.MatchString(v)
}

func interestLink(raw string, hosts []string) string {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 600 || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Path == "" || u.Path == "/" || !slices.Contains(hosts, strings.ToLower(u.Host)) || strings.ContainsAny(raw, " \t\n\r()[]<>\\\"") || strings.ContainsAny(u.Path, "\r\n\\") {
		return ""
	}
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return ""
	}
	for k := range q {
		switch strings.ToLower(k) {
		case "access_token", "token", "password", "signature", "key", "secret", "redirect", "redirect_uri":
			return ""
		case "fbclid", "gclid":
			q.Del(k)
		default:
			if strings.HasPrefix(strings.ToLower(k), "utm_") {
				q.Del(k)
			}
		}
	}
	u.RawQuery = q.Encode()
	u.Path = strings.TrimSuffix(u.Path, "/")
	if unsafeInterest(u.Path+" "+u.RawQuery) || strings.Contains(strings.ToLower(u.Path), "/login") {
		return ""
	}
	return u.String()
}

type interestAngle struct {
	match         *regexp.Regexp
	label, action string
}

var angles = []interestAngle{
	{regexp.MustCompile(`(?i)checkpoint|\bresume\b|\binterrupt(ed|ion)?\b|\brecover(y|ing)?\b|long[- ]running|长任务|断点|中断|恢复执行|跨会话`), "长任务恢复", "中断一次任务再继续，核对已完成步骤是否重复执行"},
	{regexp.MustCompile(`(?i)context (window|management|compaction|engineering)|compaction|上下文|压缩记忆`), "上下文管理", "用同一段长对话对比压缩前后遗漏的约束"},
	{regexp.MustCompile(`(?i)orchestrat|tool[- ]?(calls?|use|calling)|function calling|工具调用|工具编排|多智能体|多代理|MCP (server|client)`), "工具编排", "模拟工具超时，核对重试是否产生重复操作"},
	{regexp.MustCompile(`(?i)benchmark|evaluat|evals?\b|实测|评测|基准测试|对照实验|跑分`), "实测与评测", "先看测试集和对照版本，再用同一批任务复测"},
	{regexp.MustCompile(`(?i)releas(e|ed|ing)|launch(ed)?|introducing|changelog|正式发布|发布说明|开源了`), "版本发布", "查看兼容性说明，在测试环境回放一次已有任务"},
	{regexp.MustCompile(`(?i)github\.com/|repository|open.source|开源项目|代码仓库`), "代码仓库", "先核对许可证和使用示例，再用一条合成任务验证"},
}

type interestItem struct {
	record                          interestRecord
	topic, title, summary, identity string
	keys                            []string
	priority                        int
	expires                         time.Time
	fresh                           bool
	angle                           int
	evidence                        bool
	evidenceText                    string
}

func interestPlain(v string, n int) string {
	v = strings.Join(strings.Fields(briefText(v)), " ")
	return digestText(clipRunes(v, n))
}

func normalizeInterest(v string) string { return strings.ToLower(nonWord.ReplaceAllString(v, "")) }

func interestChineseEvidence(line string) bool {
	han := 0
	for _, r := range line {
		if unicode.Is(unicode.Han, r) {
			han++
		}
	}
	return han >= 12 && !unsafeInterest(line)
}

func classifyInterest(r interestRecord, now time.Time) (interestItem, string) {
	x := interestItem{record: r, angle: -1}
	all := r.title + "\n" + r.body
	if unsafeInterest(all) || unsafeInterest(r.link) || oldNews.MatchString(all) {
		return x, "主旨或旧文过滤"
	}
	if date := dateInPath.FindStringSubmatch(r.link); len(date) > 0 {
		if d, err := time.ParseInLocation(time.DateOnly, strings.Join(date[1:], "-"), beijing); err == nil && d.Before(r.at.Add(-48*time.Hour)) {
			return x, "旧文链接"
		}
	}
	if d := deadline.FindStringSubmatch(all); len(d) > 0 {
		at, err := time.ParseInLocation(time.DateOnly, d[1], beijing)
		if err != nil || at.AddDate(0, 0, 1).Before(now) {
			return x, "机会已过期"
		}
		x.expires = at
	}
	x.title = interestPlain(r.title, 32)
	if x.title == "" {
		return x, "无有效标题"
	}
	x.identity = r.source
	x.keys = []string{interestKey(r.source, r.id), interestKey(r.link), interestKey("title", normalizeInterest(r.title))}
	switch {
	case r.source == jobsSource:
		x.evidence = true
		x.topic = "求职"
		x.title = "腾讯深圳 · " + x.title
		x.summary = "招聘快照列入" + strings.TrimPrefix(r.body, "腾讯 · 深圳 · ") + "，投递前核对职责、年限和开放状态"
		x.priority = 90
		if !strings.Contains(r.body, "技术管理") {
			x.priority += 5
		}
		x.keys = []string{interestJobVersion(r)}
	case bank.MatchString(all) && bankChange.MatchString(all):
		x.evidence = true
		x.topic = "港卡"
		a, b, p, d := account.FindString(all), bank.FindString(all), population.FindString(all), effective.FindStringSubmatch(all)
		if a == "" || p == "" || len(d) == 0 || !bankChange.MatchString(r.body) {
			return x, "银行适用条件不足"
		}
		kind := "个人经验，须复核条款"
		u, _ := url.Parse(r.link)
		if slices.Contains([]string{"www.hsbc.com.hk", "www.bochk.com", "www.hangseng.com", "www.sc.com"}, u.Host) {
			kind = "银行原文"
		}
		x.title = b + " · " + a
		x.summary = p + "，" + d[1] + "起。" + kind + "，请核对" + bankChange.FindString(r.body) + "条件"
		for _, line := range sentenceBreak.Split(r.body, -1) {
			if zhText.MatchString(line) && bankChange.MatchString(line) && len([]rune(line)) <= 34 {
				x.summary += "。" + interestPlain(line, 34)
				break
			}
		}
		x.priority = 75
	case interview.MatchString(all):
		x.evidence = true
		x.topic = "求职"
		role, round, subject := roleName.FindString(all), roundName.FindString(all), jobTopic.FindString(r.body)
		if role == "" || round == "" || subject == "" || now.Sub(r.at) > 7*24*time.Hour {
			return x, "面经缺少岗位轮次或考点"
		}
		x.title = role + " · " + round + "面经"
		x.summary = "个人复盘提到" + subject + "。练习题：怎样在实际项目中验证" + subject + "方案的效果？"
		x.priority = 65
	default:
		u, _ := url.Parse(r.link)
		if u != nil && strings.EqualFold(u.Hostname(), "github.com") {
			line, _, _ := strings.Cut(r.body, "\n")
			first := interestFirstEnglishSentence(line)
			reviewDescription := interestReviewDescription.MatchString(clipRunes(line, 300))
			if !tech.MatchString(r.title+" "+first) && !reviewDescription {
				return x, "仓库主旨不符合兴趣"
			}
		}
		if !tech.MatchString(r.title+"\n"+clipRunes(r.body, 600)) || len([]rune(strings.TrimSpace(r.body))) < 12 {
			return x, "缺乏技术证据"
		}
		focus := r.title + "\n" + clipRunes(r.body, 600)
		for i, a := range angles {
			if a.match.MatchString(focus) || i == len(angles)-1 && repoLink.MatchString(r.link) {
				x.angle = i
				break
			}
		}
		if x.angle < 0 {
			return x, "没有具体工程进展"
		}
		a := angles[x.angle]
		x.topic = "AI 工程"
		repo := repoLink.FindStringSubmatch(r.link)
		if len(repo) == 0 {
			repo = repoLink.FindStringSubmatch(clipRunes(r.body, 600))
		}
		if len(repo) > 0 {
			project := strings.TrimSuffix(strings.TrimSuffix(repo[1], "."), ".git")
			x.identity = interestKey("project", strings.ToLower(project))
			x.title = interestPlain(project, 32)
			x.priority += 8
			if x.angle == len(angles)-1 {
				x.keys = append(x.keys, x.identity)
			}
		} else if !zhText.MatchString(r.title) {
			name := tech.FindString(all)
			if v := versionEvent.FindString(all); v != "" {
				name = v
			}
			x.title = name + " · " + a.label
		}
		if version := versionEvent.FindString(all); version != "" && a.label == "版本发布" {
			x.keys = append(x.keys, interestKey("release", normalizeInterest(version)))
		}
		x.summary = "原文涉及" + a.label + "。可在 Personal Agent 中" + a.action
		if claim, evidence, ok := ruleInterestClaim(r.body); ok {
			x.summary = claim.chinese + "。" + claim.action
			x.evidence = true
			x.evidenceText = interestPlain(evidence, 220)
		}
		previous := ""
		for _, line := range sentenceBreak.Split(r.body, -1) {
			line = strings.TrimSpace(line)
			if interestChineseEvidence(line) && interestChinesePractice.MatchString(line) && len([]rune(line)) >= 15 && len([]rune(line)) <= 100 && !unsafeInterest(line) {
				context := ""
				if strings.Contains(previous, "压缩") && (strings.Contains(previous, "窗口") || strings.Contains(previous, "上下文")) && len([]rune(previous)) <= 45 && !unsafeInterest(previous) {
					context = previous + "。"
					x.title = "Harness · 上下文压缩与交接"
				}
				x.summary = "来源帖子介绍的做法：" + interestPlain(context+line, 150)
				if strings.Contains(line, "%") || strings.Contains(line, "％") {
					x.summary += "（数字为来源帖子所述，尚待核对原始实验）"
				}
				x.evidence = true
				x.evidenceText = interestPlain(context+line, 150)
				break
			}
			previous = line
		}
		x.priority += 70 + len(angles) - x.angle
	}
	if r.source != jobsSource {
		if body := normalizeInterest(briefText(r.body)); len([]rune(body)) >= 18 {
			x.keys = append(x.keys, interestKey("body", body))
		}
	}
	if !x.expires.IsZero() {
		x.summary = "截止 " + x.expires.Format(time.DateOnly) + "。" + x.summary
	}
	if unsafeInterest(x.title + " " + x.summary + " " + r.link) {
		return x, "成稿过滤"
	}
	return x, ""
}
