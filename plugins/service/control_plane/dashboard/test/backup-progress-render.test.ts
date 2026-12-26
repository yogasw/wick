import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {test} from 'node:test';
import {runInNewContext} from 'node:vm';
import {compile} from 'svelte/compiler';
import ts from 'typescript';
import * as polling from '../src/status-polling.ts';

// The dashboard's tsc command does not inspect Svelte template expressions.
// Execute the actual compiled checkedAt text expression with only the
// scheduler bindings that the component really imports, so undefined names
// fail even when no Chromium binary is available. Browser behavior remains
// covered separately by the backup-progress E2E fixture.
test('checked backup progress renders the shared bounded polling policy',()=>{
  const source=readFileSync(new URL('../src/BackupProgress.svelte',import.meta.url),'utf8');
  const code=compile(source,{filename:'BackupProgress.svelte',generate:'client'}).js.code;
  const parsed=ts.createSourceFile('backup-progress.js',code,ts.ScriptTarget.ESNext,true,ts.ScriptKind.JS);
  const bindings: Record<string,unknown>={};
  let hint: ts.TemplateExpression|undefined;
  function visit(node:ts.Node){
    if(ts.isImportDeclaration(node)&&ts.isStringLiteral(node.moduleSpecifier)&&node.moduleSpecifier.text==='./status-polling.ts'){
      const names=node.importClause?.namedBindings;
      if(names&&ts.isNamedImports(names))for(const named of names.elements){
        const key=(named.propertyName??named.name).text as keyof typeof polling;
        bindings[named.name.text]=polling[key];
      }
    }
    if(ts.isTemplateExpression(node)&&node.head.text.startsWith('Checked ')&&node.getText(parsed).includes('Auto-refresh checks every'))hint=node;
    ts.forEachChild(node,visit);
  }
  visit(parsed);
  assert.ok(hint,'compiled checkedAt hint is present');
  const time=hint.templateSpans[0].expression;
  assert.ok(ts.isBinaryExpression(time)&&ts.isIdentifier(time.left),'checkedAt rendered value is a dynamic parameter');
  const checked='26/12/2026, 21:00:00';
  bindings[time.left.text]=checked;
  const rendered=runInNewContext(hint.getText(parsed),bindings,{timeout:100});
  assert.match(rendered,/^Checked 26\/12\/2026, 21:00:00\./);
  assert.match(rendered,new RegExp(`Auto-refresh checks every ${polling.ACTIVE_STATUS_POLL_MS/1000} seconds`));
  assert.match(rendered,new RegExp(`up to ${polling.ACTIVE_STATUS_WINDOW_MS/60_000} minutes`));
  assert.match(rendered,/Use Refresh progress when idle/);
  assert.doesNotMatch(rendered,/seconds when idle/);
});
