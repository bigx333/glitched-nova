package thread

import (
	"strings"

	"github.com/egoist/mygo/ui/editor"
)

// composerCodeLanguage is an entry of a code block's language picker: ID is
// what the fence's info string holds, "" for plain text.
type composerCodeLanguage struct{ ID, Label string }

// composerCodeLanguages are the languages the picker offers, as T3 Code's
// composer does.
var composerCodeLanguages = []composerCodeLanguage{
	{"", "Plain text"},
	{"asm", "Assembly"},
	{"bash", "Bash"},
	{"c", "C"},
	{"cpp", "C++"},
	{"csharp", "C#"},
	{"css", "CSS"},
	{"dart", "Dart"},
	{"diff", "Diff"},
	{"dockerfile", "Dockerfile"},
	{"elixir", "Elixir"},
	{"go", "Go"},
	{"graphql", "GraphQL"},
	{"haskell", "Haskell"},
	{"html", "HTML"},
	{"java", "Java"},
	{"javascript", "JavaScript"},
	{"json", "JSON"},
	{"jsx", "JSX"},
	{"kotlin", "Kotlin"},
	{"lua", "Lua"},
	{"markdown", "Markdown"},
	{"php", "PHP"},
	{"powershell", "PowerShell"},
	{"python", "Python"},
	{"r", "R"},
	{"ruby", "Ruby"},
	{"rust", "Rust"},
	{"scala", "Scala"},
	{"scss", "SCSS"},
	{"sql", "SQL"},
	{"svelte", "Svelte"},
	{"swift", "Swift"},
	{"systemverilog", "SystemVerilog"},
	{"toml", "TOML"},
	{"tsx", "TSX"},
	{"typescript", "TypeScript"},
	{"verilog", "Verilog"},
	{"vhdl", "VHDL"},
	{"vue", "Vue"},
	{"xml", "XML"},
	{"yaml", "YAML"},
	{"zig", "Zig"},
}

// composerCodeLanguageAliases maps other names of a language to its ID.
var composerCodeLanguageAliases = map[string]string{
	"assembly":       "asm",
	"cs":             "csharp",
	"c++":            "cpp",
	"js":             "javascript",
	"md":             "markdown",
	"plaintext":      "",
	"py":             "python",
	"rb":             "ruby",
	"rs":             "rust",
	"s":              "asm",
	"sh":             "bash",
	"shell":          "bash",
	"sv":             "systemverilog",
	"system-verilog": "systemverilog",
	"text":           "",
	"ts":             "typescript",
	"txt":            "",
	"yml":            "yaml",
}

// composerCodeLanguageEntry returns the picker's entry for a fence
// language or one of its aliases, case-insensitively.
func composerCodeLanguageEntry(lang string) (composerCodeLanguage, bool) {
	id := strings.ToLower(lang)
	if alias, ok := composerCodeLanguageAliases[id]; ok {
		id = alias
	}
	for _, l := range composerCodeLanguages {
		if l.ID == id {
			return l, true
		}
	}
	return composerCodeLanguage{}, false
}

// composerCodeLanguageLabel is how the picker names a fence language: an
// unknown one by itself.
func composerCodeLanguageLabel(lang string) string {
	if l, ok := composerCodeLanguageEntry(lang); ok {
		return l.Label
	}
	return lang
}

// composerCodeLanguageID is the picker entry a fence language selects: an
// unknown one is its own.
func composerCodeLanguageID(lang string) string {
	if l, ok := composerCodeLanguageEntry(lang); ok {
		return l.ID
	}
	return lang
}

// composerCodeLanguageItems lists the picker's entries for a block whose
// fence names lang: an unknown language leads the list as its own entry,
// so picking another doesn't lose it.
func composerCodeLanguageItems(lang string) []composerCodeLanguage {
	if _, ok := composerCodeLanguageEntry(lang); ok {
		return composerCodeLanguages
	}
	return append([]composerCodeLanguage{{lang, lang}}, composerCodeLanguages...)
}

// filterComposerCodeLanguages keeps the entries whose label or ID holds
// query, with the entry an alias names (ts, yml) first.
func filterComposerCodeLanguages(items []composerCodeLanguage, query string) []composerCodeLanguage {
	needle := strings.ToLower(strings.TrimSpace(query))
	if needle == "" {
		return items
	}
	aliased := -1
	if l, ok := composerCodeLanguageEntry(needle); ok {
		for i, it := range items {
			if it.ID == l.ID {
				aliased = i
				break
			}
		}
	}
	var out []composerCodeLanguage
	if aliased >= 0 {
		out = append(out, items[aliased])
	}
	for i, it := range items {
		if i != aliased && (strings.Contains(strings.ToLower(it.Label), needle) || strings.Contains(it.ID, needle)) {
			out = append(out, it)
		}
	}
	return out
}

// composerCodeTokenizer returns the reply highlighter's tokenizer for a
// fence language, or nil for one it doesn't color.
func composerCodeTokenizer(lang string) editor.Tokenizer {
	id := composerCodeLanguageID(lang)
	switch id {
	case "":
		return nil
	case "tsx":
		id = "typescript"
	case "jsx":
		id = "javascript"
	case "vue":
		id = "html"
	}
	if l := editor.LanguageNamed(id); l != nil {
		return l.Tokenizer
	}
	return nil
}
