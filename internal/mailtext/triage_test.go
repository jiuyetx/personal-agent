package mailtext

import (
	"testing"

	gmail "google.golang.org/api/gmail/v1"
)

func triageMessage(labels []string, subject, from, snippet string) *gmail.Message {
	return &gmail.Message{
		LabelIds: labels,
		Snippet:  snippet,
		Payload: &gmail.MessagePart{Headers: []*gmail.MessagePartHeader{
			{Name: "Subject", Value: subject},
			{Name: "From", Value: from},
		}},
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name     string
		m        *gmail.Message
		category string
		priority string
	}{
		{"interview", triageMessage([]string{"INBOX"}, "面试邀请", "HR <hr@example.org>", "请确认时间"), "求职", "高"},
		{"promo", triageMessage([]string{"INBOX", "CATEGORY_PROMOTIONS"}, "年终大促 5 折", "shop@example.org", "unsubscribe"), "推广", "低"},
		{"important billing", triageMessage([]string{"INBOX", "IMPORTANT"}, "Your invoice is ready", "billing@example.org", "amount due"), "财务", "高"},
		{"updates", triageMessage([]string{"INBOX", "CATEGORY_UPDATES"}, "Weekly product updates", "news@example.org", "digest"), "资讯", "中"},
		{"plain", triageMessage([]string{"INBOX"}, "周末聚餐", "friend@example.org", "老地方见"), "其他", "中"},
		{"otp", triageMessage([]string{"INBOX"}, "验证码", "service@example.org", "您的验证码是 123456"), "安全", "高"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Classify(c.m)
			if got.Category != c.category || got.Priority != c.priority {
				t.Fatalf("got %+v want %s/%s", got, c.category, c.priority)
			}
		})
	}
}
