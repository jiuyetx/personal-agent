package policy

// Google tools are available only to the bound personal account. Provider
// scopes are checked independently when the connector performs the operation.
func googleRisk(tool string) Risk {
	switch tool {
	case "google.calendar.create", "google.calendar.move", "google.calendar.delete", "google.calendar.init", "google.gmail.send":
		return Confirm
	case "google.connect", "google.exchange", "google.disconnect", "google.sync", "google.reject", "google.resolve":
		return Write
	case "google.gmail.search", "google.gmail.get", "google.gmail.summary", "google.gmail.draft", "google.gmail.reply", "google.gmail.interview",
		"google.calendar.list", "google.calendar.free", "google.poll", "google.trace", "google.health", "google.status", "google.info", "google.brief", "google.help":
		return Read
	}
	return ""
}
