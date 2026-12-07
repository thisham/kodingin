import * as assert from 'node:assert/strict';
import { withContext, type PromptContext } from '../context';

/** Table-driven checks for prompt context composition. */
export function testWithContext(): void {
  const context: PromptContext = { text: 'Active file: a.go (go)', label: 'a.go:3-5' };
  const cases: { name: string; prompt: string; context?: PromptContext; want: string }[] = [
    { name: 'no context', prompt: 'fix it', want: 'fix it' },
    {
      name: 'with context',
      prompt: 'fix it',
      context,
      want: 'Active file: a.go (go)\n\nTask: fix it',
    },
    { name: 'prompt untouched', prompt: '  fix it  ', want: '  fix it  ' },
  ];
  for (const tt of cases) {
    assert.equal(withContext(tt.prompt, tt.context), tt.want, tt.name);
  }
}
