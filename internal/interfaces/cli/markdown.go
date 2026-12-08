package cli

import (
	"regexp"
	"strings"
)

// Background colours for diff words: red = deleted, green = inserted.
const (
	bgRed         = "\033[41m"
	bgGreen       = "\033[42m"
	maxDiffTokens = 512
)

// terminalStyles is the single source of truth for SGR sequences the CLI emits.
// plainOutput strips them, terminalText keeps them, and the pinned transcript's
// truncation logic relies on every style ending in 'm'.
var terminalStyles = []string{reset, bold, dim, red, green, yellow, cyan, mag, bgRed, bgGreen}

var (
	mdFence    = regexp.MustCompile("^\\s*(`{3,}|~{3,})")
	mdHeading  = regexp.MustCompile("^(#{1,6})\\s+(.*)$")
	mdBullet   = regexp.MustCompile("^(\\s*)[-*+]\\s+(.*)$")
	mdOrdered  = regexp.MustCompile("^(\\s*)(\\d+)[.)]\\s+(.*)$")
	mdQuote    = regexp.MustCompile("^\\s*>\\s?(.*)$")
	mdRule     = regexp.MustCompile(`^\s*(?:-{3,}|\*{3,}|_{3,})\s*$`)
	mdTableSep = regexp.MustCompile(`^\s*\|?\s*:?-{3,}:?\s*(?:\|\s*:?-{3,}:?\s*)*\|?\s*$`)
	mdLink     = regexp.MustCompile(`!?\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	// Go's regexp has no backreferences, so each delimiter gets its own branch.
	mdStrong   = regexp.MustCompile(`\*\*(.+?)\*\*|__(.+?)__`)
	mdEmphasis = regexp.MustCompile(`\*([^*\s][^*]*?)\*|_([^_\s][^_]*?)_`)
	mdStrike   = regexp.MustCompile(`~~(.+?)~~`)
	mdHTMLTag  = regexp.MustCompile(`</?[A-Za-z][^>]*>`)
)

// renderMarkdown converts common markdown to plain text with ANSI styling.
// Fenced blocks tagged as diffs render a word-level comparison (red background
// for deleted words, green for inserted words). Every emitted SGR sequence is
// in terminalStyles, so the pinned transcript keeps the styling.
func renderMarkdown(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var out []string
	for i := 0; i < len(lines); {
		loc := mdFence.FindStringSubmatchIndex(lines[i])
		if loc != nil {
			marker := lines[i][loc[2]:loc[3]][:1]
			lang := strings.ToLower(strings.TrimSpace(strings.Trim(lines[i][loc[3]:], " \t{}")))
			var body []string
			i++
			for ; i < len(lines); i++ {
				if end := mdFence.FindStringSubmatchIndex(lines[i]); end != nil && lines[i][end[2]:end[3]][:1] == marker {
					i++
					break
				}
				body = append(body, lines[i])
			}
			out = append(out, renderCodeBlock(lang, body)...)
			continue
		}
		out = append(out, renderMarkdownLine(lines[i]))
		i++
	}
	return strings.Join(out, "\n")
}

func renderCodeBlock(lang string, body []string) []string {
	if isDiffLang(lang) {
		return renderDiffBlock(body)
	}
	out := make([]string, 0, len(body)+2)
	label := lang
	if label == "" {
		label = "code"
	}
	out = append(out, dim+"┌─ "+label+reset)
	for _, l := range body {
		out = append(out, dim+"│ "+reset+mdHTMLTag.ReplaceAllString(l, ""))
	}
	out = append(out, dim+"└─"+reset)
	return out
}

func isDiffLang(lang string) bool {
	switch lang {
	case "diff", "patch", "udiff", "gitdiff", "git-diff":
		return true
	}
	return strings.Contains(lang, "diff")
}

// renderDiffBlock renders +/- lines with word-level highlights. A run of '-'
// lines followed by '+' lines is paired so unchanged words stay neutral.
func renderDiffBlock(body []string) []string {
	out := make([]string, 0, len(body))
	for i := 0; i < len(body); {
		l := body[i]
		switch {
		case strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "---"):
			out = append(out, bold+l+reset)
			i++
		case strings.HasPrefix(l, "@@"):
			out = append(out, cyan+l+reset)
			i++
		case strings.HasPrefix(l, "-"):
			var del, ins []string
			for i < len(body) && strings.HasPrefix(body[i], "-") && !strings.HasPrefix(body[i], "---") {
				del = append(del, body[i][1:])
				i++
			}
			for i < len(body) && strings.HasPrefix(body[i], "+") && !strings.HasPrefix(body[i], "+++") {
				ins = append(ins, body[i][1:])
				i++
			}
			for _, d := range renderHunk(del, ins, true) {
				out = append(out, bgRed+red+"-"+reset+bgRed+d+reset)
			}
			for _, n := range renderHunk(ins, del, false) {
				out = append(out, bgGreen+green+"+"+reset+bgGreen+n+reset)
			}
		default:
			out = append(out, dim+" "+l+reset)
			i++
		}
	}
	return out
}

// renderHunk renders each line of `lines` against its counterpart. Words that
// are not present on the other side keep the line's background colour; shared
// words are reset to the terminal's default background.
func renderHunk(lines, other []string, deleted bool) []string {
	bg := bgGreen
	if deleted {
		bg = bgRed
	}
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		if i >= len(other) {
			out = append(out, line)
			continue
		}
		var b strings.Builder
		for _, op := range wordDiff(wordTokens(other[i]), wordTokens(line)) {
			switch op.kind {
			case '=':
				b.WriteString(reset + op.text + reset + bg)
			case '+':
				b.WriteString(bg + op.text + reset + bg)
			}
		}
		out = append(out, b.String())
	}
	return out
}

// wordTokens splits a line into words and the whitespace/punctuation between
// them so the diff never loses characters.
func wordTokens(s string) []string {
	var out []string
	for len(s) > 0 {
		i := 0
		if isWordByte(s[0]) {
			for i < len(s) && isWordByte(s[i]) {
				i++
			}
		} else {
			for i < len(s) && !isWordByte(s[i]) {
				i++
			}
		}
		if i == 0 {
			i++
		}
		out = append(out, s[:i])
		s = s[i:]
	}
	return out
}

func isWordByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c >= 0x80
}

type wordOp struct {
	kind byte // '=' common, '-' deleted, '+' inserted
	text string
}

// wordDiff is an LCS over word tokens. It preserves the exact concatenation of
// the "own" side for equal + inserted operations.
func wordDiff(a, b []string) []wordOp {
	n, m := len(a), len(b)
	// Cap the LCS table to keep long tool previews cheap; beyond the cap the
	// whole line is highlighted on both sides.
	if n > maxDiffTokens || m > maxDiffTokens {
		return []wordOp{{'+', strings.Join(b, "")}}
	}
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var ops []wordOp
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, wordOp{'=', b[j]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			ops = append(ops, wordOp{'-', a[i]})
			i++
		default:
			ops = append(ops, wordOp{'+', b[j]})
			j++
		}
	}
	for ; j < m; j++ {
		ops = append(ops, wordOp{'+', b[j]})
	}
	return ops
}

func renderMarkdownLine(line string) string {
	if mdRule.MatchString(line) {
		return dim + strings.Repeat("─", 40) + reset
	}
	if m := mdHeading.FindStringSubmatch(line); m != nil {
		return bold + renderInline(m[2]) + reset
	}
	if m := mdQuote.FindStringSubmatch(line); m != nil {
		return dim + "│ " + reset + renderInline(m[1])
	}
	if m := mdBullet.FindStringSubmatch(line); m != nil {
		return m[1] + cyan + "• " + reset + renderInline(m[2])
	}
	if m := mdOrdered.FindStringSubmatch(line); m != nil {
		return m[1] + cyan + m[2] + ". " + reset + renderInline(m[3])
	}
	if mdTableSep.MatchString(line) {
		return dim + line + reset
	}
	if strings.Contains(line, "|") && strings.Count(line, "|") >= 2 {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		for i := range cells {
			cells[i] = renderInline(strings.TrimSpace(cells[i]))
		}
		return strings.Join(cells, dim+" │ "+reset)
	}
	return renderInline(line)
}

// renderInline applies inline markdown. Inline code spans are protected from
// other substitutions with NUL-delimited placeholders.
func renderInline(s string) string {
	s = mdHTMLTag.ReplaceAllString(s, "")
	var code []string
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '`' {
			start := i
			i++
			for i < len(s) && s[i] == '`' {
				i++
			}
			n := i - start
			j := strings.Index(s[i:], strings.Repeat("`", n))
			if j < 0 {
				b.WriteString(s[start:i])
				continue
			}
			code = append(code, s[i:i+j])
			b.WriteString("\x00" + string(rune('A'+len(code)-1)) + "\x00")
			i += j + n
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	s = b.String()
	s = mdLink.ReplaceAllString(s, "$1"+dim+" ($2)"+reset)
	s = mdStrong.ReplaceAllString(s, bold+"$1$2"+reset)
	s = mdEmphasis.ReplaceAllString(s, dim+"$1$2"+reset)
	s = mdStrike.ReplaceAllString(s, dim+"$1"+reset)
	for i, span := range code {
		s = strings.ReplaceAll(s, "\x00"+string(rune('A'+i))+"\x00", yellow+span+reset)
	}
	return s
}
