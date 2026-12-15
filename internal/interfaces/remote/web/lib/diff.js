// Line diff with word-level highlights, matching the CLI's previews: deleted
// words on a red background, inserted words on a green one.

import { h } from './dom.js';

const MAX_CELLS = 4_000_000;

// lcsOps returns [op, a, b] steps ('=', '-', '+') between token arrays a and b.
function lcsOps(a, b) {
  // Trim the shared head and tail first; most edits are small.
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  let endA = a.length; let endB = b.length;
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) { endA--; endB--; }
  const ops = [];
  for (let k = 0; k < start; k++) ops.push(['=', a[k], b[k]]);
  const A = a.slice(start, endA); const B = b.slice(start, endB);
  const n = A.length; const m = B.length;
  if (n * m > MAX_CELLS) {
    for (const x of A) ops.push(['-', x, null]);
    for (const y of B) ops.push(['+', null, y]);
  } else if (n || m) {
    const w = m + 1;
    const dp = new Uint32Array((n + 1) * w);
    for (let i = n - 1; i >= 0; i--) {
      for (let j = m - 1; j >= 0; j--) {
        dp[i * w + j] = A[i] === B[j] ? dp[(i + 1) * w + j + 1] + 1 : Math.max(dp[(i + 1) * w + j], dp[i * w + j + 1]);
      }
    }
    let i = 0; let j = 0;
    while (i < n && j < m) {
      if (A[i] === B[j]) { ops.push(['=', A[i], B[j]]); i++; j++; }
      else if (dp[(i + 1) * w + j] >= dp[i * w + j + 1]) ops.push(['-', A[i++], null]);
      else ops.push(['+', null, B[j++]]);
    }
    while (i < n) ops.push(['-', A[i++], null]);
    while (j < m) ops.push(['+', null, B[j++]]);
  }
  for (let k = endA; k < a.length; k++) ops.push(['=', a[k], b[k - endA + endB]]);
  return ops;
}

const words = (s) => s.match(/\s+|[\p{L}\p{N}_]+|[^\s\p{L}\p{N}_]/gu) || [];

// wordSpans renders one side of a changed line pair with changed words marked.
function wordPair(oldLine, newLine) {
  const ops = lcsOps(words(oldLine), words(newLine));
  const del = []; const ins = [];
  for (const [op, a, b] of ops) {
    if (op === '=') { del.push(a); ins.push(b); }
    else if (op === '-') del.push(h('mark', { class: 'w-del', text: a }));
    else ins.push(h('mark', { class: 'w-ins', text: b }));
  }
  return [del, ins];
}

// stats counts added and removed lines.
export function diffStats(before, after) {
  let add = 0; let del = 0;
  for (const [op] of lcsOps(splitLines(before), splitLines(after))) {
    if (op === '+') add++;
    if (op === '-') del++;
  }
  return { add, del };
}

function splitLines(s) {
  if (!s) return [];
  const l = s.split('\n');
  if (l[l.length - 1] === '') l.pop();
  return l;
}

// renderDiff shows a unified diff with a few lines of context around changes.
export function renderDiff(before, after, { context = 3 } = {}) {
  const ops = lcsOps(splitLines(before), splitLines(after));
  const rows = [];
  let oldNo = 0; let newNo = 0;
  for (let k = 0; k < ops.length; k++) {
    const [op, a, b] = ops[k];
    if (op === '=') { oldNo++; newNo++; rows.push({ op, oldNo, newNo, text: a }); continue; }
    // Pair a run of deletions with the following insertions for word marks.
    const dels = []; const insl = [];
    while (k < ops.length && ops[k][0] === '-') dels.push(ops[k++][1]);
    while (k < ops.length && ops[k][0] === '+') insl.push(ops[k++][2]);
    k--;
    const pairs = Math.min(dels.length, insl.length);
    const delNodes = []; const insNodes = [];
    dels.forEach((d, idx) => { delNodes.push(idx < pairs ? wordPair(d, insl[idx])[0] : [h('mark', { class: 'w-del', text: d })]); });
    insl.forEach((s, idx) => { insNodes.push(idx < pairs ? wordPair(dels[idx], s)[1] : [h('mark', { class: 'w-ins', text: s })]); });
    for (const nodes of delNodes) { oldNo++; rows.push({ op: '-', oldNo, newNo: '', nodes }); }
    for (const nodes of insNodes) { newNo++; rows.push({ op: '+', oldNo: '', newNo, nodes }); }
  }
  const keep = new Array(rows.length).fill(false);
  rows.forEach((r, idx) => {
    if (r.op === '=') return;
    for (let d = Math.max(0, idx - context); d <= Math.min(rows.length - 1, idx + context); d++) keep[d] = true;
  });
  const out = h('div', { class: 'diffview', role: 'table', 'aria-label': 'Changes' });
  if (!rows.some((r) => r.op !== '=')) {
    out.append(h('div', { class: 'diff-empty', text: 'No changes.' }));
    return out;
  }
  let gap = false;
  rows.forEach((r, idx) => {
    if (!keep[idx]) { gap = true; return; }
    if (gap) { out.append(h('div', { class: 'diff-gap', text: '⋯' })); gap = false; }
    const cls = r.op === '+' ? 'ins' : r.op === '-' ? 'del' : '';
    out.append(h('div', { class: 'diff-row ' + cls, role: 'row' },
      h('span', { class: 'ln', text: r.oldNo || '' }),
      h('span', { class: 'ln', text: r.newNo || '' }),
      h('span', { class: 'sign', text: r.op === '=' ? ' ' : r.op }),
      h('span', { class: 'code' }, r.nodes || r.text)));
  });
  return out;
}
