package cli

import "strings"

// diffLine lists the tokens of one side of a change. Words that also appear on
// the other side keep the default background; only changed words are marked.
type diffLine struct {
	prefix string // "- " for deleted, "+ " for inserted
	bg     string // background SGR for this side
	ops    []wordOp
}

// renderChange renders the comparison between old (deleted) and new (inserted)
// text for an edit_file approval preview. Deleted words have a red background
// and inserted words a green one; shared words keep the default background.
func renderChange(old, new string) string {
	oldLines := strings.Split(old, "\n")
	newLines := strings.Split(new, "\n")
	var out []string
	for _, l := range diffLines(oldLines, newLines, true) {
		out = append(out, formatDiffLine(l))
	}
	for _, l := range diffLines(newLines, oldLines, false) {
		out = append(out, formatDiffLine(l))
	}
	return strings.Join(out, "\n")
}

// diffLines returns one entry per line of `lines`, comparing it with the
// counterpart at the same index. Extra lines are fully highlighted.
func diffLines(lines, other []string, deleted bool) []diffLine {
	out := make([]diffLine, 0, len(lines))
	for i, line := range lines {
		prefix, bg := "+ ", bgGreen
		if deleted {
			prefix, bg = "- ", bgRed
		}
		d := diffLine{prefix: prefix, bg: bg}
		ops := []wordOp{{'+', line}}
		if i < len(other) {
			ops = wordDiff(wordTokens(other[i]), wordTokens(line))
		}
		d.ops = ops
		out = append(out, d)
	}
	return out
}

func formatDiffLine(l diffLine) string {
	var b strings.Builder
	b.WriteString("  ")
	b.WriteString(l.bg)
	b.WriteString(l.prefix)
	for _, op := range l.ops {
		switch op.kind {
		case '=':
			b.WriteString(reset + op.text + reset + l.bg)
		case '+':
			b.WriteString(l.bg + op.text + reset + l.bg)
		}
	}
	b.WriteString(reset)
	return b.String()
}

// diffFence renders a plain-text fenced diff for non-ANSI output (redirected
// stdout, NO_COLOR or TERM=dumb). The VS Code webview parses these fences and
// highlights the word-level comparison with red (deleted) and green (inserted)
// backgrounds. The terminal path uses renderChange instead.
func diffFence(old, new string) string {
	// Unified-diff headers let the renderer distinguish metadata from content.
	var b strings.Builder
	b.WriteString("```diff\n--- a/before\n+++ b/after\n")
	for _, l := range strings.Split(old, "\n") {
		b.WriteString("-" + l + "\n")
	}
	for _, l := range strings.Split(new, "\n") {
		b.WriteString("+" + l + "\n")
	}
	b.WriteString("```")
	return b.String()
}

// additionsFence renders a newly written file as a fenced insertion block.
// The leading "+++ b/" header labels it as a file-level addition.
func additionsFence(lines []string) string {
	var b strings.Builder
	b.WriteString("```diff\n+++ b/new file\n")
	for _, l := range lines {
		b.WriteString("+" + l + "\n")
	}
	b.WriteString("```")
	return b.String()
}

// renderAdditions renders a newly written file with a green background.
func renderAdditions(content string) string {
	var b strings.Builder
	for _, l := range strings.Split(content, "\n") {
		b.WriteString("  " + bgGreen + "+ " + l + reset + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}
