import assert from 'node:assert/strict';
import path from 'node:path';
import { test } from 'vitest';
import ts from 'typescript';

test('public transport contracts accept supported requests and reject wrong methods, bodies and responses', () => {
  const configPath = path.resolve('tests/types/tsconfig.json');
  const configuration = ts.readConfigFile(configPath, ts.sys.readFile);
  assert.equal(configuration.error, undefined);
  const parsed = ts.parseJsonConfigFileContent(
    configuration.config,
    ts.sys,
    path.dirname(configPath),
  );
  assert.deepEqual(parsed.errors, []);
  function compile(loosenReadBodies) {
    const host = ts.createCompilerHost(parsed.options);
    const readFile = host.readFile;
    host.readFile = (filename) => {
      const source = readFile(filename);
      return loosenReadBodies && filename === path.resolve('src/lib/api-contracts.d.ts')
        ? source.replace('body?: never', 'body?: unknown')
        : source;
    };
    return ts.getPreEmitDiagnostics(ts.createProgram(parsed.fileNames, parsed.options, host));
  }
  const diagnostics = compile(false);
  assert.equal(
    diagnostics.length,
    0,
    ts.formatDiagnosticsWithColorAndContext(diagnostics, {
      getCanonicalFileName: (filename) => filename,
      getCurrentDirectory: ts.sys.getCurrentDirectory,
      getNewLine: () => '\n',
    }),
  );
  // The compiler host supplies a controlled faulty declaration in memory.
  // The checkout remains unchanged, and the same oracle must reject the fault.
  assert.ok(
    compile(true).some(
      (diagnostic) =>
        diagnostic.code === 2578 &&
        diagnostic.file.text
          .slice(diagnostic.start, diagnostic.start + diagnostic.length)
          .includes('Reading an account cannot change its password'),
    ),
    'loosening GET request bodies escaped the negative contract test',
  );
}, 35000);
