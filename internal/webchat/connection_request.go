package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"personal-agent/internal/chat"
)

// This describes a verified blocker without exposing account credentials or
// allowing provider or model output to choose an OAuth URL.
type connectionRequired struct {
	Kind    string `json:"kind"`
	Mode    string `json:"mode"`
	Account string `json:"account,omitempty"`
	Reason  string `json:"reason"`
	Resume  bool   `json:"resume"`
}

func (e *connectionRequired) Error() string {
	if e.Reason == "missing" {
		if e.Account != "" {
			return "no such " + e.Kind + " connection; ask the user to connect that account"
		}
		return "no " + e.Kind + " account is connected; ask the user to connect in the app"
	}
	return fmt.Sprintf("%s connection needs %s access (%s); ask the user to connect in the app", e.Kind, e.Mode, e.Reason)
}

type connectionCheckpoint struct {
	mu             sync.Mutex
	blocked        *connectionRequired
	mayHaveChanged bool
	multiple       bool
}

func (c *connectionCheckpoint) wrap(tool chat.Tool) chat.Tool {
	run := tool.Run
	tool.Run = func(ctx context.Context, raw json.RawMessage) (string, error) {
		c.mu.Lock()
		blocked := c.blocked
		c.mu.Unlock()
		if blocked != nil && !tool.ReadOnly {
			return "", blocked
		}
		result, err := run(ctx, raw)
		var needed *connectionRequired
		c.mu.Lock()
		defer c.mu.Unlock()
		if errors.As(err, &needed) {
			if c.blocked == nil {
				copy := *needed
				c.blocked = &copy
			} else if needed.Kind != c.blocked.Kind || needed.Account != c.blocked.Account || needed.Mode != c.blocked.Mode {
				c.multiple = true
			}
		} else if !tool.ReadOnly {
			// A mutation may have reached its store even if the response failed.
			c.mayHaveChanged = true
		}
		return result, err
	}
	return tool
}

func (c *connectionCheckpoint) event() *connectionRequired {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.blocked == nil {
		return nil
	}
	c.blocked.Resume = !c.mayHaveChanged && !c.multiple
	return c.blocked
}
