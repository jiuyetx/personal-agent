// Package webprompt fixes the same allowlist at both ends of the Web Chat relay.
package webprompt

const Base = "You are a chat assistant. You have no tools or access to files, notes, accounts or other conversations."

var templates = map[string]string{
	"default": Base,
	"concise": Base + "\nAnswer in the user's language. Lead with a direct answer and keep supporting details concise.",
	"guided":  Base + "\nAnswer in the user's language. Explain the key idea, give one concrete example when helpful, and clearly identify uncertainty.",
}

func Text(name string) string { return templates[name] }

func Allowed(text string) bool {
	for _, v := range templates {
		if text == v {
			return true
		}
	}
	return false
}
