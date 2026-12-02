export default {
  export: 'Export', import: 'Import', design: 'Design table', ddl: 'View DDL', pendingBlocked: '{n} changes are not submitted; submit or revert them first',
  submit: 'Submit', revertAll: 'Revert all', previewSQL: 'Preview SQL', filters: 'Filters', readOnly: 'Read-only', openConsole: 'Open in console',
  wherePh: "e.g. status = 'paid' AND amount > 100, press Enter", rows: 'rows', total: '{n} rows in total', count: 'Count rows', pending: '{n} pending changes',
  prev: 'Previous page', next: 'Next page', discardTitle: 'Discard pending changes?', discardHint: '{n} changes are not submitted and will be lost on reload.', discard: 'Discard and reload',
  prodTitle: 'Submit to production?', prodHint: '“{name}” is marked as production. {n} changes will be applied.', applyFailed: 'Change {n} failed, everything was rolled back: {err}', applied: 'Submitted {n} changes',
  previewCmd: 'Preview commands', nonAtomic: 'These changes do not run in one transaction: if one fails, the ones already applied stay.',
  applyFailedPartial: 'Change {n} failed; the {applied} changes before it were applied and stay: {err}', applyFailedNone: 'Change {n} failed, nothing was applied: {err}',
  kw: { filter: 'Filter', sort: 'Sort', projection: 'Projection', query: 'Query' },
  examplePh: 'e.g. {example}, press Enter', exampleShort: 'e.g. {example}', esWherePh: 'Query DSL (JSON) or query string, e.g. {example}',
  key: { ttl: 'TTL', noExpire: 'No expiry', seconds: '{n} s', encoding: 'Encoding', memory: 'Memory', length: 'Length' },
}
