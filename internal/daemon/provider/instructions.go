package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// InstructionSection is a part of what Nova tells an agent, by whose name the agent
// knows which one changed.
type InstructionSection struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

var sectionNameEscaper = strings.NewReplacer(
	"&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;",
	"\r", "&#13;", "\n", "&#10;",
)

// Match the section markers without touching other tags such as <section-title>.
var sectionMarker = regexp.MustCompile(`<(section(?:[\s/>]|$)|/section\s*>)`)

func (s InstructionSection) String() string {
	name := sectionNameEscaper.Replace(s.Name)
	text := sectionMarker.ReplaceAllString(s.Text, "&lt;$1")
	return "<section name=\"" + name + "\">\n" + text + "\n</section>"
}

// JoinInstructions returns sections as one text.
func JoinInstructions(sections []InstructionSection) string {
	texts := make([]string, len(sections))
	for i, s := range sections {
		texts[i] = s.String()
	}
	return strings.Join(texts, "\n\n")
}

// instructionsNow comes before all of the instructions where a conversation may
// have earlier ones.
const instructionsNow = "These are Glitched Nova's instructions as they are now. They replace all that Glitched Nova gave you earlier in this conversation.\n\n"

// instructionsChanged comes before the sections that changed.
const instructionsChanged = "Glitched Nova's instructions have changed. Each section here replaces the earlier one of that name, and the others still apply."

// InstructionsTold is what a conversation was last told: a fingerprint of each
// section's text by its name. It is nil for one of which that isn't known.
type InstructionsTold map[string]string

// FingerprintInstructions returns what a conversation knows once it was told sections.
func FingerprintInstructions(sections []InstructionSection) InstructionsTold {
	told := make(InstructionsTold, len(sections))
	for _, s := range sections {
		sum := sha256.Sum256([]byte(s.Text))
		told[s.Name] = hex.EncodeToString(sum[:8])
	}
	return told
}

// instructionsUpdate is what to tell a resumed conversation about the
// instructions it has, or "" if they are still the same.
func (r SessionRequest) instructionsUpdate() string {
	if len(r.Instructions) == 0 {
		return ""
	}
	if r.InstructionsTold == nil {
		return instructionsNow + JoinInstructions(r.Instructions)
	}
	now := FingerprintInstructions(r.Instructions)
	var b strings.Builder
	for _, s := range r.Instructions {
		if r.InstructionsTold[s.Name] != now[s.Name] {
			b.WriteString("\n\n" + s.String())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.InstructionsTold)) {
		if _, still := now[name]; !still {
			b.WriteString("\n\nThis section no longer applies: " + sectionNameEscaper.Replace(name))
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return instructionsChanged + b.String()
}

// asInstructions marks text, in a message, as Nova's rather than the user's. It is
// for agents that take instructions into a conversation in no other way.
func asInstructions(text string) string {
	return instructionsStart + strings.ReplaceAll(text, instructionsEnd, "\n[/ System Instructions]") + instructionsEnd
}

const instructionsStart, instructionsEnd = "[System Instructions]\n", "\n[/System Instructions]"

// withoutInstructions returns a message without the update that it begins with, if
// there is one.
func withoutInstructions(message string) string {
	if strings.HasPrefix(message, instructionsStart+instructionsNow) || strings.HasPrefix(message, instructionsStart+instructionsChanged) {
		if _, rest, ok := strings.Cut(message, instructionsEnd); ok {
			return strings.TrimPrefix(rest, "\n")
		}
	}
	return message
}
