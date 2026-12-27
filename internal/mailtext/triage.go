package mailtext

import (
	"slices"
	"strings"

	gmail "google.golang.org/api/gmail/v1"
)

// Triage is a heuristic label for one message. Category and Priority are
// display strings; Priority is one of 高/中/低.
type Triage struct {
	Category string
	Priority string
}

var (
	careerWords = []string{"面试", "interview", "offer", "招聘", "简历", "职位", "入职", "recruit", "hr@", "校招", "内推"}
	moneyWords  = []string{"invoice", "账单", "付款", "支付", "银行", "信用卡", "工资", "薪资", "报销", "payout", "billing", "receipt", "转账", "退款"}
	travelWords = []string{"机票", "航班", "酒店", "行程", "booking", "flight", "hotel", "trip", "登机", "退票", "改签"}
	secureWords = []string{"验证码", "verification", "verify", "登录", "login", "安全", "password", "otp", "二次验证", "异常登录", "passwordless"}
	workWords   = []string{"项目", "project", "standup", "周报", "review", "部署", "deploy", "工单", "ticket", "客户", "合同", "签署", "需求", "排期", "会议纪要"}
	urgentWords = []string{"请尽快", "尽快", "urgent", "asap", "立即", "马上", "截止", "deadline", "action required", "请回复", "请查收", "需要你确认", "待确认", "important", "reminder", "邀请", "invite", "会议", "meeting", "面试", "interview", "offer", "验证码", "verification code"}
)

func hasWord(text string, words []string) bool {
	for _, w := range words {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// Classify assigns a display category and priority from Gmail system labels
// plus subject/sender/snippet keywords. It never executes mail content.
func Classify(m *gmail.Message) Triage {
	text := strings.ToLower(Header(m, "Subject") + " " + Header(m, "From") + " " + m.Snippet)
	labels := m.LabelIds
	cat := "其他"
	switch {
	case slices.Contains(labels, "CATEGORY_PROMOTIONS"):
		cat = "推广"
	case slices.Contains(labels, "CATEGORY_SOCIAL"):
		cat = "社交"
	case slices.Contains(labels, "CATEGORY_UPDATES"):
		cat = "资讯"
	case slices.Contains(labels, "CATEGORY_FORUMS"):
		cat = "论坛"
	case slices.Contains(labels, "CATEGORY_PERSONAL"):
		cat = "个人"
	}
	switch {
	case hasWord(text, careerWords):
		cat = "求职"
	case hasWord(text, moneyWords):
		cat = "财务"
	case hasWord(text, travelWords):
		cat = "出行"
	case hasWord(text, secureWords):
		cat = "安全"
	case hasWord(text, workWords):
		cat = "工作"
	}
	priority := "中"
	switch {
	case slices.Contains(labels, "CATEGORY_PROMOTIONS"), slices.Contains(labels, "CATEGORY_FORUMS"):
		priority = "低"
	case slices.Contains(labels, "CATEGORY_SOCIAL"):
		priority = "低"
	}
	if hasWord(text, urgentWords) || slices.Contains(labels, "IMPORTANT") {
		priority = "高"
	}
	return Triage{Category: cat, Priority: priority}
}
