// Package markdown is Glitched Nova's own copy of MyGo's ui/markdown view
// (github.com/egoist/mygo v1.0.0-beta.4, MIT; see LICENSE in this directory),
// used for chat messages on desktop and mobile, and for pages and panes,
// so code blocks take Mermaid hooks and the view's context menu
// and inline links can carry our items.
// It still imports MyGo's public ui/markdown/parser.
//
// Divergences from upstream, to carry over when re-syncing with a MyGo
// bump (copy ui/markdown/*.go over, then reapply these):
//   - view.go: Options.SelectionMenu and its call in build's ContextMenu,
//     after Copy as Markdown.
//   - mygo_shims.go replaces MyGo's internal/l10n (labels are English
//     only) and internal/text (standsAlone); code.go, frontmatter.go,
//     image.go, reveal.go and view.go call the shims instead.
//   - view_test.go reads testdata/extras.md, copied from MyGo's
//     ui/markdown/parser/testdata, instead of parser/testdata.
//   - code.go, spans.go and table.go draw with Nova's theme tokens: a
//     header strip on code blocks, inline code as a padded chip, and
//     tables with a caption header, hairline rows, no outer box, and
//     tabular figures.
//   - code.go: CodeBlockWithActions lets callers inject header actions
//     before CopyButton while keeping DefaultCodeBlock's layout, and
//     CodeBlockFrame also swaps the caption and body. Options.Code falls
//     back to the lowercased fence language.
//   - view.go, spans.go and copy.go: Options.InlineLink makes a link an
//     inline element (a widget piece) or plain text; it copies as the
//     link's text, and as its Markdown source.
//   - doc.go, mygo_shims.go, view_selectionmenu_test.go,
//     code_actions_test.go and inlinelink_test.go are ours.
package markdown
