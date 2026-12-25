package quiz

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
)

const CapacityV1 = "go-capacity-v1"

const capacitySyntax = "只提交 Go 布尔表达式，最多 200 字符。限 used、limit 两个整数的比较，允许括号、!、&&、||。"

var capacityQuestion = Question{
	Key: "go-capacity", Topic: "go", Version: "1", RuleVersion: CapacityV1,
	Prompt: "队列已用 used 个位置，当前上限为 limit，缩容后已用可能超过上限。补全 canEnqueue 的返回值，只有仍有空位才允许再入队一项。" + capacitySyntax,
}

var capacityRetest = Question{
	Key: "retest-go-capacity", Topic: "go", Version: "1", RuleVersion: CapacityV1,
	Prompt: "将队列入口改成过载保护。补全 reject 的返回值，已用位置 used 达到或超过动态上限 limit 时拒绝入队。" + capacitySyntax,
}

// This exercise is deliberately finite. With two integer variables and no
// arithmetic, only the three orderings can affect a valid expression.
func scoreCapacity(q Question, answer string) (Grade, error) {
	if q.Topic != "go" || q.Version != "1" || (q.Key != capacityQuestion.Key && q.Key != capacityRetest.Key) {
		return Grade{}, ErrRule
	}
	cases := [][2]int{{1, 3}, {2, 2}, {3, 1}, {0, 0}}
	g := Grade{Status: Pending, Confidence: "low", RuleVersion: q.RuleVersion, Max: len(cases)}
	unrecognized := func() (Grade, error) {
		g.Evidence = []Evidence{{Criterion: "表达式格式", Detail: capacitySyntax + "需要人工复核。"}}
		return g, nil
	}
	if len([]rune(answer)) > 200 || strings.ContainsAny(answer, "/;") {
		return unrecognized()
	}
	expr, err := parser.ParseExpr(answer)
	if err != nil {
		return unrecognized()
	}
	for _, pair := range cases {
		used, limit := pair[0], pair[1]
		got, ok := compareCapacity(expr, used, limit)
		if !ok {
			return unrecognized()
		}
		want := used < limit
		if q.Key == capacityRetest.Key {
			want = !want
		}
		if got == want {
			g.Points++
		}
		g.Evidence = append(g.Evidence, Evidence{
			Criterion: fmt.Sprintf("used=%d, limit=%d", used, limit), Matched: got == want,
			Detail: fmt.Sprintf("期望 %t，实际 %t。", want, got),
		})
	}
	g.Status, g.Confidence = Fail, "high"
	if g.Points == g.Max {
		g.Status = Pass
	}
	return g, nil
}

// Never evaluate user code. Even an unreachable branch must be in the
// grammar, so false conditions cannot mask an unsupported expression.
func compareCapacity(expr ast.Expr, used, limit int) (bool, bool) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.UnaryExpr:
		value, ok := compareCapacity(e.X, used, limit)
		return !value, ok && e.Op == token.NOT
	case *ast.BinaryExpr:
		if e.Op == token.LAND || e.Op == token.LOR {
			x, left := compareCapacity(e.X, used, limit)
			y, right := compareCapacity(e.Y, used, limit)
			if e.Op == token.LAND {
				return x && y, left && right
			}
			return x || y, left && right
		}
		operand := func(v ast.Expr) (int, bool) {
			if id, ok := ast.Unparen(v).(*ast.Ident); ok {
				switch id.Name {
				case "used":
					return used, true
				case "limit":
					return limit, true
				}
			}
			return 0, false
		}
		x, left := operand(e.X)
		y, right := operand(e.Y)
		if !left || !right {
			return false, false
		}
		switch e.Op {
		case token.LSS:
			return x < y, true
		case token.GTR:
			return x > y, true
		case token.EQL:
			return x == y, true
		case token.NEQ:
			return x != y, true
		case token.LEQ:
			return x <= y, true
		case token.GEQ:
			return x >= y, true
		}
	}
	return false, false
}
