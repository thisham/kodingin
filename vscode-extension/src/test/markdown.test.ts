import * as assert from 'node:assert/strict';
import { compareWords, diffTokens, parseDiff, renderDiffHTML, renderMarkdown } from '../markdown';

export function testDiffTokens(): void {
  const cases: { input: string; want: string }[] = [
    { input: '', want: '' },
    { input: 'a b', want: 'a b' },
    { input: 'func(a, b int) { 日本語 }', want: 'func(a, b int) { 日本語 }' },
    { input: '  \t\n', want: '  \t\n' },
  ];
  for (const tt of cases) {
    assert.equal(diffTokens(tt.input).join(''), tt.want, tt.input);
  }
}

export function testCompareWords(): void {
  const cases: { name: string; other: string; own: string; want: string; changed: string }[] = [
    { name: 'identical', other: 'return a', own: 'return a', want: 'return a', changed: '' },
    { name: 'replaced', other: 'return old', own: 'return new', want: 'return new', changed: 'new' },
    { name: 'inserted', other: 'a', own: 'a b', want: 'a b', changed: ' b' },
  ];
  for (const tt of cases) {
    const marks = compareWords(tt.other, tt.own, 'ins');
    assert.equal(marks.map((m) => m.text).join(''), tt.want, tt.name);
    const highlighted = marks.filter((m) => m.kind === 'ins').map((m) => m.text).join('');
    assert.equal(highlighted, tt.changed, `${tt.name}: highlighted words`);
  }
}

export function testParseDiff(): void {
  const cases: { name: string; body: string[]; want: string[] }[] = [
    {
      name: 'unified headers',
      body: ['--- a/x.go', '+++ b/x.go', '@@ -1 +1 @@', '-old', '+new', ' context'],
      want: ['meta', 'meta', 'meta', 'del', 'ins', 'context'],
    },
    { name: 'tool preview', body: ['-return oldValue', '+return newValue'], want: ['del', 'ins'] },
  ];
  for (const tt of cases) {
    assert.deepEqual(parseDiff(tt.body).lines.map((l) => l.kind), tt.want, tt.name);
  }
}

export function testRenderDiffHTML(): void {
  const cases: { name: string; body: string[]; want: string[]; absent?: string[] }[] = [
    {
      name: 'word comparison',
      body: ['-return oldValue', '+return newValue'],
      want: ['diff-line del', '<span class="del">oldValue</span>', 'diff-line ins', '<span class="ins">newValue</span>', '<span class="same">return </span>'],
    },
    {
      name: 'insertion only',
      body: ['+++ b/new file', '+added'],
      want: ['diff-line ins', '<span class="ins">added</span>', 'diff-line meta'],
      absent: ['diff-line del'],
    },
    {
      name: 'escaping',
      body: ['-<script>x</script>', '+<b>y</b>'],
      want: ['&lt;', '&gt;'],
      absent: ['<script>'],
    },
  ];
  for (const tt of cases) {
    const got = renderDiffHTML(tt.body);
    for (const want of tt.want) {
      assert.ok(got.includes(want), `${tt.name}: missing ${want} in ${got}`);
    }
    for (const a of tt.absent ?? []) {
      assert.ok(!got.includes(a), `${tt.name}: unexpected ${a} in ${got}`);
    }
  }
}

export function testRenderMarkdown(): void {
  const cases: { name: string; input: string; want: string[]; absent?: string[] }[] = [
    { name: 'heading', input: '# Summary', want: ['<h1>Summary</h1>'] },
    { name: 'bold and code', input: 'Use **go test** with `go vet`', want: ['<strong>go test</strong>', '<code>go vet</code>'] },
    { name: 'list', input: '- one\n- two', want: ['<ul>', '<li>one</li>', '<li>two</li>', '</ul>'] },
    { name: 'ordered', input: '1. first\n2. second', want: ['<ol>', '<li>first</li>'] },
    { name: 'quote and rule', input: '> note\n\n---', want: ['<blockquote>note</blockquote>', '<hr>'] },
    { name: 'link', input: '[docs](https://example.com)', want: ['md-link', 'https://example.com'] },
    { name: 'code fence', input: '```go\nfmt.Println("hi")\n```', want: ['code-label">go', '<code>fmt.Println(&quot;hi&quot;)</code>'] },
    { name: 'html stripped', input: '<img src=x onerror=alert(1)>', want: ['<p></p>'], absent: ['&lt;img', '<img', 'alert'] },
    { name: 'diff fence', input: '```diff\n-old\n+new\n```', want: ['diff-line del', 'diff-line ins'] },

  ];
  for (const tt of cases) {
    const got = renderMarkdown(tt.input);
    for (const want of tt.want) {
      assert.ok(got.includes(want), `${tt.name}: missing ${want} in ${got}`);
    }
    for (const a of tt.absent ?? []) {
      assert.ok(!got.includes(a), `${tt.name}: unexpected ${a} in ${got}`);
    }
  }
}

export function testStreamingOpenFence(): void {
  const open = renderMarkdown('```go\nfmt.Println("hi")', true);
  assert.ok(open.includes('code open'), 'open fence should stay plain code');
  assert.ok(open.includes('fmt.Println'), 'partial content should be visible');
  const closed = renderMarkdown('```go\nfmt.Println("hi")\n```');
  assert.ok(!closed.includes('code open'), 'closed fence should render normally');
  const partialDiff = renderMarkdown('```diff\n-old', true);
  assert.ok(partialDiff.includes('code open'), 'partial diff should stay plain code');
  assert.ok(partialDiff.includes('old'), 'partial diff content should be visible');
}
