package cli

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/thisham/kodingin/internal/domain/conversation"
)

func TestRenderMarkdown(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		want        []string
		absent      []string
	}{
		{
			name:  "heading and bold",
			input: "# Summary\n\nThis is **bold** text.",
			want:  []string{bold + "Summary" + reset, bold + "bold" + reset},
		},
		{
			name:   "bullet and inline code",
			input:  "- use `go test`",
			want:   []string{"• ", yellow + "go test" + reset},
			absent: []string{"`go test`"},
		},
		{
			name:  "ordered list and link",
			input: "1. see [docs](https://example.com)",
			want:  []string{"1. ", "docs" + dim + " (https://example.com)" + reset},
		},
		{
			name:  "quote and rule",
			input: "> note\n\n---",
			want:  []string{"│ ", strings.Repeat("─", 40)},
		},
		{
			name:  "fenced code",
			input: "```go\nfmt.Println(\"hi\")\n```",
			want:  []string{"┌─ go", `fmt.Println("hi")`, "└─"},
		},
		{
			name:   "html is stripped",
			input:  "<b>hello</b> **world**",
			want:   []string{"hello " + bold + "world" + reset},
			absent: []string{"<b>"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := renderMarkdown(tt.input)
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in %q", want, got)
				}
			}
			for _, a := range tt.absent {
				if strings.Contains(got, a) {
					t.Errorf("unexpected %q in %q", a, got)
				}
			}
		})
	}
}

func TestRenderDiffBlock(t *testing.T) {
	for _, tt := range []struct {
		name  string
		block string
		want  []string
	}{
		{
			name:  "changed word",
			block: "```diff\n-return oldValue\n+return newValue\n```",
			want:  []string{bgRed + "oldValue" + reset, bgGreen + "newValue" + reset},
		},
		{
			name:  "pure deletion and insertion",
			block: "```diff\n--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-removed\n+added\n```",
			want:  []string{bold + "--- a/x.go" + reset, bold + "+++ b/x.go" + reset, cyan + "@@ -1 +1 @@" + reset, bgRed + "removed" + reset, bgGreen + "added" + reset},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := renderMarkdown(tt.block)
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in %q", want, got)
				}
			}
		})
	}
}

func TestWordDiff(t *testing.T) {
	for _, tt := range []struct {
		name, a, b string
		wantOps    []wordOp
	}{
		{"identical", "return a", "return a", []wordOp{{'=', "return"}, {'=', " "}, {'=', "a"}}},
		{"replaced", "return old", "return new", []wordOp{{'=', "return"}, {'=', " "}, {'-', "old"}, {'+', "new"}}},
		{"inserted", "a", "a b", []wordOp{{'=', "a"}, {'+', " "}, {'+', "b"}}},
		{"deleted", "a b", "a", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ops := wordDiff(wordTokens(tt.a), wordTokens(tt.b))
			var own strings.Builder
			for _, op := range ops {
				if op.kind != '-' {
					own.WriteString(op.text)
				}
			}
			if own.String() != tt.b {
				t.Fatalf("own side = %q, want %q", own.String(), tt.b)
			}
			if tt.wantOps != nil {
				if fmt.Sprint(ops) != fmt.Sprint(tt.wantOps) {
					t.Fatalf("ops = %v, want %v", ops, tt.wantOps)
				}
			}
		})
	}
}

func TestRenderHunkHighlightsOnlyChangedWords(t *testing.T) {
	for _, tt := range []struct {
		name, a, b string
		highlight  bool
	}{
		{"identical", "return a", "return a", false},
		{"replaced", "return old", "return new", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			styled := renderHunk([]string{tt.b}, []string{tt.a}, false)[0]
			if stripStyles(styled) != tt.b {
				t.Fatalf("plain text changed: %q", styled)
			}
			// A changed word is preceded by bgGreen; shared words by reset.
			if strings.Contains(styled, bgGreen+"new") != tt.highlight {
				t.Fatalf("highlight = %v, want %v: %q", strings.Contains(styled, bgGreen+"new"), tt.highlight, styled)
			}
		})
	}
}

func TestWordTokensLossless(t *testing.T) {
	for _, s := range []string{"", "a b", "func(a, b int) { 日本語 }", "  \t\n"} {
		if got := strings.Join(wordTokens(s), ""); got != s {
			t.Errorf("wordTokens(%q) = %q", s, got)
		}
	}
}

func TestRenderChange(t *testing.T) {
	for _, tt := range []struct {
		name, old, new string
		want           []string
	}{
		{
			name: "word comparison",
			old:  "return oldValue",
			new:  "return newValue",
			want: []string{bgRed + "- ", bgGreen + "+ ", reset + "return" + reset + bgRed, reset + "return" + reset + bgGreen, bgRed + "oldValue" + reset, bgGreen + "newValue" + reset},
		},
		{
			name: "line added",
			old:  "one",
			new:  "one\ntwo",
			want: []string{bgGreen + "two" + reset},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := renderChange(tt.old, tt.new)
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in %q", want, got)
				}
			}
		})
	}
}

func TestDiffFences(t *testing.T) {
	for _, tt := range []struct {
		name, got, want string
	}{
		{"edit", diffFence("old line", "new line"), "```diff\n--- a/before\n+++ b/after\n-old line\n+new line\n```"},
		{"write", additionsFence([]string{"a", "b"}), "```diff\n+++ b/new file\n+a\n+b\n```"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestDiffStylesStrippedByPlainOutput(t *testing.T) {
	var b bytes.Buffer
	styled := renderChange("return oldValue", "return newValue")
	if _, err := (plainOutput{&b}).Write([]byte(styled)); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	if strings.Contains(got, "\033[") {
		t.Fatalf("ANSI survived plain output: %q", got)
	}
	if !strings.Contains(got, "- return oldValue") || !strings.Contains(got, "+ return newValue") {
		t.Fatalf("plain diff lost text: %q", got)
	}
}

func TestDiffStylesKeptByTerminalText(t *testing.T) {
	styled := renderChange("old", "new")
	got := terminalText(styled, true)
	if got != styled {
		t.Fatalf("terminalText changed styling: %q != %q", got, styled)
	}
	if strings.Contains(terminalText(styled, false), "\033[") {
		t.Fatal("terminalText kept styling when colour is off")
	}
}

func TestPreviewOutputModes(t *testing.T) {
	call := conversation.ToolCall{
		Name:      "edit_file",
		Arguments: `{"path":"x.go","old_string":"return oldValue","new_string":"return newValue"}`,
	}
	for _, tt := range []struct {
		name  string
		plain bool
		want  []string
	}{
		{"styled terminal", false, []string{bgRed + "- ", bgGreen + "+ ", bgRed + "oldValue" + reset, bgGreen + "newValue" + reset}},
		{"plain output", true, []string{"```diff", "-return oldValue", "+return newValue"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			buf := &bytes.Buffer{}
			r := &REPL{out: buf}
			if tt.plain {
				r.out = plainOutput{buf}
			}
			r.preview(call)
			got := buf.String()
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q in %q", want, got)
				}
			}
		})
	}
}

func stripStyles(s string) string {
	for _, style := range terminalStyles {
		s = strings.ReplaceAll(s, style, "")
	}
	return s
}
