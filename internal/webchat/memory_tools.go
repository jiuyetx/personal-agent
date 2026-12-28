package webchat

import (
	"context"
	"encoding/json"

	"personal-agent/internal/chat"
)

func memoryControls(st *store, owner int64) []chat.Tool {
	return []chat.Tool{
		{
			Name:        "memory_update",
			Description: "Correct one exact saved memory at the user's explicit request. Resolve its ID with memory_search first and ask if more than one matches.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"content":{"type":"string"},"kind":{"type":"string","enum":["profile","preference","episode","note"]}},"required":["id","content","kind"],"additionalProperties":false}`),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var q struct{ ID, Kind, Content string }
				if decodeStrict(raw, &q) != nil || !validID.MatchString(q.ID) || q.Kind == "" {
					return "", errInvalid
				}
				if _, err := st.saveMemory(ctx, owner, q.ID, memoryRequest{Kind: q.Kind, Content: q.Content}); err != nil {
					return "", err
				}
				return "记忆已更正。", nil
			},
		},
		{
			Name:        "memory_forget",
			Description: "Delete one exact saved memory at the user's explicit request. Resolve it with memory_search first and ask if more than one matches. This does not delete any conversation.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var q struct{ ID string }
				if decodeStrict(raw, &q) != nil || !validID.MatchString(q.ID) {
					return "", errInvalid
				}
				if err := st.removeMemory(ctx, owner, q.ID); err != nil {
					return "", err
				}
				return "记忆已删除。", nil
			},
		},
	}
}
