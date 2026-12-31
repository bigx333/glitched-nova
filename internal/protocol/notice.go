package protocol

// PartNotice is the type of the only part of a message in which Nova tells the user
// something about the agent, such as that it doesn't get full access. Its first line
// is what the chat shows, and the rest is for a user who opens it.
const PartNotice = "notice"

// IsNotice reports whether m is one.
func IsNotice(m Message) bool {
	return m.Role == RoleSystem && len(m.Parts) == 1 && m.Parts[0].Type == PartNotice
}
