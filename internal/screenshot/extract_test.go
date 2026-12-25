package screenshot

import (
	"strings"
	"testing"
)

func TestScreenshotReviewFields(t *testing.T) {
	for _, tc := range []struct {
		lines []string
		want  Fields
		final bool
	}{
		{[]string{" 考点：Go ", "题干：怎样释放", "相关资源？", "", "我的答案：", "defer cancel()"}, Fields{"go", "怎样释放\n相关资源？", "defer cancel()"}, true},
		{[]string{"Topic: Java", "Question: Is i++ atomic?"}, Fields{"java", "Is i++ atomic?", ""}, true},
		{[]string{"无标签的题干", "第二行"}, Fields{"", "无标签的题干\n第二行", ""}, false},
	} {
		got := parse(tc.lines)
		if got != tc.want || !got.Valid(false) || got.Valid(true) != tc.final {
			t.Fatalf("unexpected OCR fields for %q: %+v", tc.lines, got)
		}
	}
	for _, bad := range []Fields{
		{Topic: "go", Question: "  "},
		{Topic: "../go", Question: "题干"},
		{Question: strings.Repeat("问", 901)},
		{Question: "题干", Answer: strings.Repeat("答", 501)},
		{Question: "题干", Answer: "bad\x00"},
	} {
		if bad.Valid(false) || bad.Valid(true) {
			t.Error("invalid screenshot accepted")
		}
	}
}
