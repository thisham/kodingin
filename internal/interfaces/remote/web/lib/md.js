// Safe Markdown renderer: builds DOM nodes directly, never HTML strings, so
// model output cannot inject markup. Covers what the agent writes: headings,
// paragraphs, lists, block quotes, fenced code, tables, rules and inline
// code, bold, italic, strikethrough and links (http, https and mailto only).

import { h } from './dom.js';

export function renderMarkdown(src) {
  const root = h('div', { class: 'md' });
  const lines = String(src ?? '').replace(/\r\n?/g, '\n').split('\n');
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    const fence = line.match(/^\s*(```+|~~~+)\s*([\w+-]*)/);
    if (fence) {
      const close = fence[1];
      const body = [];
      i++;
      while (i < lines.length && !lines[i].trim().startsWith(close)) body.push(lines[i++]);
      i++;
      const code = h('code', { text: body.join('\n') });
      if (fence[2]) code.dataset.lang = fence[2];
      root.append(fence[2] === 'diff' ? diffBlock(body) : h('pre', null, code));
      continue;
    }
    if (!line.trim()) { i++; continue; }
    const head = line.match(/^(#{1,6})\s+(.*)$/);
    if (head) {
      root.append(h('h' + Math.min(head[1].length + 1, 6), null, inline(head[2])));
      i++;
      continue;
    }
    if (/^\s*([-*_])(\s*\1){2,}\s*$/.test(line)) { root.append(h('hr')); i++; continue; }
    if (/^\s*>/.test(line)) {
      const body = [];
      while (i < lines.length && /^\s*>/.test(lines[i])) body.push(lines[i++].replace(/^\s*>\s?/, ''));
      root.append(h('blockquote', null, [...renderMarkdown(body.join("\n")).childNodes]));
      continue;
    }
    if (/^\s*\|.*\|\s*$/.test(line) && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1])) {
      const rows = [];
      while (i < lines.length && /^\s*\|.*\|\s*$/.test(lines[i])) rows.push(lines[i++]);
      root.append(table(rows));
      continue;
    }
    const item = line.match(/^(\s*)([-*+]|\d+[.)])\s+(.*)$/);
    if (item) {
      const ordered = /\d/.test(item[2]);
      const list = h(ordered ? 'ol' : 'ul');
      while (i < lines.length) {
        const m = lines[i].match(/^(\s*)([-*+]|\d+[.)])\s+(.*)$/);
        if (!m || /\d/.test(m[2]) !== ordered) break;
        const parts = [m[3]];
        i++;
        while (i < lines.length && lines[i].trim() && /^\s{2,}/.test(lines[i]) && !/^\s*([-*+]|\d+[.)])\s+/.test(lines[i])) parts.push(lines[i++].trim());
        const task = parts[0].match(/^\[( |x|X)\]\s+(.*)$/);
        const li = h('li', null, task ? [h('input', { type: 'checkbox', disabled: true, checked: task[1] !== ' ' }), ' ', inline(task[2])] : inline(parts.join(' ')));
        if (m[1].length >= 2) li.classList.add('nested');
        list.append(li);
      }
      root.append(list);
      continue;
    }
    const para = [];
    while (i < lines.length && lines[i].trim() && !/^(#{1,6}\s|\s*```|\s*~~~|\s*>|\s*([-*+]|\d+[.)])\s+)/.test(lines[i])) para.push(lines[i++].trim());
    if (!para.length) para.push(lines[i++].trim());
    root.append(h('p', null, inline(para.join(' '))));
  }
  return root;
}

function table(rows) {
  const cells = (r) => r.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map((c) => c.trim());
  const head = cells(rows[0]);
  const body = rows.slice(2).map(cells);
  return h('div', { class: 'table-wrap' },
    h('table', null,
      h('thead', null, h('tr', null, head.map((c) => h('th', null, inline(c))))),
      h('tbody', null, body.map((r) => h('tr', null, r.map((c) => h('td', null, inline(c))))))));
}

function diffBlock(lines) {
  return h('pre', { class: 'diff' }, lines.map((l) => {
    const cls = l.startsWith('+') && !l.startsWith('+++') ? 'ins' : l.startsWith('-') && !l.startsWith('---') ? 'del' : l.startsWith('@@') ? 'hunk' : '';
    return h('span', { class: 'line ' + cls, text: l + '\n' });
  }));
}

const INLINE = /(`+)([\s\S]*?[^`])\1(?!`)|\*\*([^*]+)\*\*|__([^_]+)__|~~([^~]+)~~|\*([^*\s][^*]*)\*|(?<![\w])_([^_\s][^_]*)_(?![\w])|\[([^\]]+)\]\(((?:[^()\s]|\([^()\s]*\))+)(?:\s+"[^"]*")?\)|(https?:\/\/[^\s<>()]+[^\s<>().,;:!?'"])/g;

export function inline(text) {
  const out = [];
  let last = 0;
  text = String(text ?? '');
  for (const m of text.matchAll(INLINE)) {
    if (m.index > last) out.push(text.slice(last, m.index));
    last = m.index + m[0].length;
    if (m[2] !== undefined) out.push(h('code', { text: m[2].trim() === '' ? m[2] : m[2].replace(/^ (.*) $/, '$1') }));
    else if (m[3] !== undefined || m[4] !== undefined) out.push(h('strong', null, inline(m[3] ?? m[4])));
    else if (m[5] !== undefined) out.push(h('del', null, inline(m[5])));
    else if (m[6] !== undefined || m[7] !== undefined) out.push(h('em', null, inline(m[6] ?? m[7])));
    else if (m[8] !== undefined) out.push(link(m[9], inline(m[8])));
    else if (m[10] !== undefined) out.push(link(m[10], m[10]));
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

function link(href, children) {
  let ok = false;
  try {
    const u = new URL(href, 'https://invalid.example/');
    ok = ['http:', 'https:', 'mailto:'].includes(u.protocol) && !href.startsWith('/') && u.host !== 'invalid.example';
  } catch { ok = false; }
  if (!ok) return h('span', null, children);
  return h('a', { href, target: '_blank', rel: 'noopener noreferrer nofollow' }, children);
}
