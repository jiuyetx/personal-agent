package main

import (
	"encoding/json"
	"strings"
	"testing"

	"personal-agent/internal/webprompt"
)

func TestExperimentPromptAllowlist(t *testing.T) {
	for _, name := range []string{"default", "concise", "guided"} {
		for _, suffix := range []string{"", " extra instruction"} {
			system, _ := json.Marshal(webprompt.Text(name) + suffix)
			body := strings.Replace(sample(false), `"`+systemPrompt+`"`, string(system), 1)
			var in input
			if in.valid([]byte(body), sampleModel) != (suffix == "") {
				t.Fatal("unexpected template validation", name, suffix)
			}
		}
	}
}
