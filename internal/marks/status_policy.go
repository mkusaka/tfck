package marks

// joinStatus combines what is known about two parts of a value: "error" if a
// mark is certainly present, "deferred" if it may be, and "" if it is not.
// @ ensures (status == "error") == (a == "error" || b == "error")
// @ ensures (status == "deferred") == (a != "error" && b != "error" && (a == "deferred" || b == "deferred"))
// @ ensures status == "error" || status == "deferred" || status == ""
func joinStatus(a, b string) (status string) {
	if a == "error" || b == "error" {
		return "error"
	}
	if a == "deferred" || b == "deferred" {
		return "deferred"
	}
	return ""
}
