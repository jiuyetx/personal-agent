package wechat

import (
	"fmt"

	"personal-agent/internal/workflow"
)

func flowSummary(r workflow.Run) string {
	labels := map[workflow.Status]string{workflow.Active: "执行中", workflow.Paused: "已暂停", workflow.Cancelled: "已取消", workflow.Failed: "失败", workflow.Completed: "已完成", workflow.Expired: "已到期"}
	done := 0
	for _, s := range r.Steps {
		if !s.Finished.IsZero() {
			done++
		}
	}
	kind := "分段复习"
	if r.Kind == "watch" {
		kind = "监控笔记"
	}
	return fmt.Sprintf("%s · %s · %s %d/%d · %s", r.ID, kind, labels[r.Status], done, len(r.Steps), r.Input)
}
