/**
 * Tiny, dependency-free markdown renderer for the chat webview.
 *
 * The webview has a strict CSP (no remote scripts, no unsafe-eval) and only
 * receives text from the CLI, so a small escaping renderer is enough: blocks,
 * inline emphasis, fenced code, and word-level diff highlighting.
 */

export interface DiffMark {
  text: string;
  kind: 'same' | 'del' | 'ins';
}

/** Splits a line into word/punctuation tokens without losing characters. */
export function diffTokens(s: string): string[] {
  const out: string[] = [];
  let i = 0;
  const word = (c: string): boolean => /[\w\u0080-\uFFFF]/.test(c);
  while (i < s.length) {
    const start = i;
    const isWord = word(s[i] ?? '');
    while (i < s.length && word(s[i] ?? '') === isWord) {
      i++;
    }
    if (i === start) {
      i++;
    }
    out.push(s.slice(start, i));
  }
  return out;
}

/** LCS word comparison. `own` is the side being rendered. */
export function compareWords(other: string, own: string, kind: 'del' | 'ins'): DiffMark[] {
  const a = diffTokens(other);
  const b = diffTokens(own);
  const n = a.length;
  const m = b.length;
  if (n > 512 || m > 512) {
    return [{ text: own, kind }];
  }
  const lcs: number[][] = Array.from({ length: n + 1 }, () => Array<number>(m + 1).fill(0));
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i]![j] = a[i] === b[j] ? lcs[i + 1]![j + 1]! + 1 : Math.max(lcs[i + 1]![j]!, lcs[i]![j + 1]!);
    }
  }
  const marks: DiffMark[] = [];
  let i = 0;
  let j = 0;
  while (i < n && j < m) {
    if (a[i] === b[j]) {
      marks.push({ text: b[j]!, kind: 'same' });
      i++;
      j++;
    } else if (lcs[i + 1]![j]! >= lcs[i]![j + 1]!) {
      i++;
    } else {
      marks.push({ text: b[j]!, kind });
      j++;
    }
  }
  for (; j < m; j++) {
    marks.push({ text: b[j]!, kind });
  }
  // Coalesce adjacent marks of the same kind.
  const merged: DiffMark[] = [];
  for (const mark of marks) {
    const last = merged[merged.length - 1];
    if (last && last.kind === mark.kind) {
      last.text += mark.text;
    } else {
      merged.push({ ...mark });
    }
  }
  return merged;
}

function escapeHtml(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]!);
}

function renderInline(s: string): string {
  const codes: string[] = [];
  let text = s;
  // Protect inline code spans before applying other substitutions.
  text = text.replace(/(`+)([\s\S]*?)\1/g, (_all, _ticks: string, content: string) => {
    codes.push(`<code>${escapeHtml(content)}</code>`);
    return `\u0000${codes.length - 1}\u0000`;
  });
  // Strip raw HTML tags but escape the rest, so model output cannot inject
  // event handlers or scripts into the webview.
  text = escapeHtml(text).replace(/&lt;\/?[A-Za-z][^]*?&gt;/g, '');
  text = text
    .replace(/!?\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)/g, (_all, label: string, href: string) =>
      `<span class="md-link">${label}<span class="md-url"> (${href})</span></span>`,
    )
    .replace(/\*\*([^*]+)\*\*|__([^_]+)__/g, (_all, a: string, b: string) => `<strong>${a || b}</strong>`)
    .replace(/\*([^*\s][^*]*?)\*|_([^_\s][^_]*?)_/g, (_all, a: string, b: string) => `<em>${a || b}</em>`)
    .replace(/~~([^~]+)~~/g, '<s>$1</s>');
  text = text.replace(/\u0000(\d+)\u0000/g, (_all, i: string) => codes[Number(i)] ?? '');
  return text;
}

function renderDiffLine(prefix: string, body: string, counterpart: string | undefined, kind: 'del' | 'ins'): string {
  const marks: DiffMark[] = counterpart === undefined ? [{ text: body, kind }] : compareWords(counterpart, body, kind);
  const cells = marks
    .map((mark) => {
      const cls = mark.kind === 'same' ? 'same' : mark.kind;
      return `<span class="${cls}">${escapeHtml(mark.text)}</span>`;
    })
    .join('');
  return `<div class="diff-line ${kind}"><span class="sign">${prefix}</span><span class="body">${cells}</span></div>`;
}

export interface DiffBlock {
  lines: { kind: 'del' | 'ins' | 'meta' | 'context'; text: string }[];
}

/** Parses +/- lines from a fenced diff block. Exported for tests. */
export function parseDiff(body: string[]): DiffBlock {
  const lines: DiffBlock['lines'] = [];
  for (const line of body) {
    if (/^(---|\+\+\+|@@)/.test(line)) {
      lines.push({ kind: 'meta', text: line });
    } else if (line.startsWith('-')) {
      lines.push({ kind: 'del', text: line.slice(1) });
    } else if (line.startsWith('+')) {
      lines.push({ kind: 'ins', text: line.slice(1) });
    } else {
      lines.push({ kind: 'context', text: line });
    }
  }
  return { lines };
}

/** Renders diff lines with red (deleted) / green (inserted) backgrounds. */
export function renderDiffHTML(body: string[]): string {
  const { lines } = parseDiff(body);
  const out: string[] = ['<div class="diff">'];
  for (let i = 0; i < lines.length; ) {
    const line = lines[i]!;
    if (line.kind === 'meta' || line.kind === 'context') {
      out.push(`<div class="diff-line ${line.kind}"><span class="sign"> </span><span class="body">${escapeHtml(line.text)}</span></div>`);
      i++;
      continue;
    }
    // Pair a run of deleted lines with the following inserted lines so the
    // comparison highlights only the words that actually changed. A lone run
    // (only deletions or only insertions) has no counterpart to compare with.
    const kind = line.kind;
    const run: string[] = [];
    while (i < lines.length && lines[i]!.kind === kind) {
      run.push(lines[i]!.text);
      i++;
    }
    const other: string[] = [];
    const otherKind = kind === 'del' ? 'ins' : 'del';
    while (i < lines.length && lines[i]!.kind === otherKind) {
      other.push(lines[i]!.text);
      i++;
    }
    const deleted = kind === 'del' ? run : other;
    const inserted = kind === 'del' ? other : run;
    const paired = deleted.length > 0 && inserted.length > 0;
    const emit = (texts: string[], counterpart: string[], side: 'del' | 'ins'): void => {
      const sign = side === 'del' ? '−' : '+';
      texts.forEach((text, idx) => {
        out.push(renderDiffLine(sign, text, paired ? counterpart[idx] : undefined, side));
      });
    };
    // A pure insertion (write_file) has no deleted counterpart; otherwise the
    // two runs are compared line by line and only changed words are marked.
    emit(deleted, inserted, 'del');
    emit(inserted, deleted, 'ins');
  }
  out.push('</div>');
  return out.join('');
}

function renderCodeHTML(lang: string, body: string[]): string {
  const label = lang || 'code';
  return `<div class="code"><span class="code-label">${escapeHtml(label)}</span><pre><code>${escapeHtml(body.join('\n'))}</code></pre></div>`;
}

function renderOpenCode(lang: string, body: string[]): string {
  const label = lang || 'code';
  return `<div class="code open"><span class="code-label">${escapeHtml(label)}</span><pre><code>${escapeHtml(body.join('\n'))}</code></pre></div>`;
}

function isDiffLang(lang: string): boolean {
  return /^(diff|patch|udiff|gitdiff|git-diff)$/.test(lang) || lang.includes('diff');
}

/**
 * Renders markdown text to safe HTML. `streaming` keeps an unterminated fence
 * as plain code so partial chunks do not reflow the whole transcript.
 */
export function renderMarkdown(source: string, streaming = false): string {
  const lines = source.replace(/\r\n/g, '\n').split('\n');
  const out: string[] = [];
  let list: 'ul' | 'ol' | null = null;
  const closeList = (): void => {
    if (list) {
      out.push(`</${list}>`);
      list = null;
    }
  };
  for (let i = 0; i < lines.length; ) {
    const line = lines[i]!;
    const fence = /^\s*(`{3,}|~{3,})\s*([^\s]*)/.exec(line);
    if (fence) {
      closeList();
      const marker = fence[1]![0]!;
      const lang = (fence[2] ?? '').toLowerCase();
      const body: string[] = [];
      i++;
      let closed = false;
      while (i < lines.length) {
        if (new RegExp(`^\\s*\\${marker}{3,}`).test(lines[i]!)) {
          closed = true;
          i++;
          break;
        }
        body.push(lines[i]!);
        i++;
      }
      if (!closed && streaming) {
        out.push(renderOpenCode(lang, body));
        continue;
      }
      out.push(isDiffLang(lang) ? renderDiffHTML(body) : renderCodeHTML(lang, body));
      continue;
    }
    if (/^\s*$/.test(line)) {
      closeList();
      out.push('');
      i++;
      continue;
    }
    if (/^\s*(?:-{3,}|\*{3,}|_{3,})\s*$/.test(line)) {
      closeList();
      out.push('<hr>');
      i++;
      continue;
    }
    const heading = /^(#{1,6})\s+(.*)$/.exec(line);
    if (heading) {
      closeList();
      const level = heading[1]!.length;
      out.push(`<h${level}>${renderInline(heading[2]!)}</h${level}>`);
      i++;
      continue;
    }
    const quote = /^\s*>\s?(.*)$/.exec(line);
    if (quote) {
      closeList();
      out.push(`<blockquote>${renderInline(quote[1]!)}</blockquote>`);
      i++;
      continue;
    }
    const bullet = /^\s*[-*+]\s+(.*)$/.exec(line);
    const ordered = /^\s*\d+[.)]\s+(.*)$/.exec(line);
    if (bullet || ordered) {
      const want = bullet ? 'ul' : 'ol';
      if (list !== want) {
        closeList();
        out.push(`<${want}>`);
        list = want;
      }
      out.push(`<li>${renderInline((bullet ?? ordered)![1]!)}</li>`);
      i++;
      continue;
    }
    closeList();
    if (/^\s*\|?\s*:?-{3,}:?\s*(?:\|\s*:?-{3,}:?\s*)*\|?\s*$/.test(line)) {
      i++;
      continue;
    }
    if (line.includes('|') && (line.trim().startsWith('|') || line.split('|').length > 2)) {
      const cells = line.trim().replace(/^\||\|$/g, '').split('|').map((c) => `<span>${renderInline(c.trim())}</span>`);
      out.push(`<div class="md-row">${cells.join('<span class="md-sep">│</span>')}</div>`);
      i++;
      continue;
    }
    out.push(`<p>${renderInline(line)}</p>`);
    i++;
  }
  closeList();
  return out.join('\n');
}
