/**
 * Minimal test runner: the extension has no test-framework dependency, so
 * node's built-in test runner drives these exported table-driven functions.
 */
import './vscodeShim';
import { test } from 'node:test';
import { testBuildArgs } from './cli.test';
import { testWithContext } from './context.test';
import { testHarnessSummary, testHarnessReport, testCleanOutput, testCLISucceeded, testMarkdownWebView, testAgentEntryHTML, testStreamRendersMarkdown } from './chatView.test';
import { testRunCLI } from './runner.test';
import {
  testDiffTokens,
  testCompareWords,
  testParseDiff,
  testRenderDiffHTML,
  testRenderMarkdown,
  testStreamingOpenFence,
} from './markdown.test';

test('buildArgs', testBuildArgs);
test('withContext', testWithContext);
test('harnessSummary', testHarnessSummary);
test('harnessReport', testHarnessReport);
test('cleanOutput', testCleanOutput);
test('cliSucceeded', testCLISucceeded);
test('markdownWebView', testMarkdownWebView);
test('agentEntryHTML', testAgentEntryHTML);
test('streamRendersMarkdown', async () => testStreamRendersMarkdown());
test('runCLI (fake CLI)', async () => testRunCLI());
test('diffTokens', testDiffTokens);
test('compareWords', testCompareWords);
test('parseDiff', testParseDiff);
test('renderDiffHTML', testRenderDiffHTML);
test('renderMarkdown', testRenderMarkdown);
test('streamingOpenFence', testStreamingOpenFence);
