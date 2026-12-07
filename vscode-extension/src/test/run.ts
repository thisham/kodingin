/**
 * Minimal test runner: the extension has no test-framework dependency, so
 * node's built-in test runner drives these exported table-driven functions.
 */
import './vscodeShim';
import { test } from 'node:test';
import { testBuildArgs } from './cli.test';
import { testWithContext } from './context.test';
import { testHarnessSummary, testHarnessReport, testCleanOutput, testCLISucceeded } from './chatView.test';
import { testRunCLI } from './runner.test';

test('buildArgs', testBuildArgs);
test('withContext', testWithContext);
test('harnessSummary', testHarnessSummary);
test('harnessReport', testHarnessReport);
test('cleanOutput', testCleanOutput);
test('cliSucceeded', testCLISucceeded);
test('runCLI (fake CLI)', async () => testRunCLI());
