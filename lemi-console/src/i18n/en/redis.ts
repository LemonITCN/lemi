// Redis driver UI strings (src/drivers/redis).
export default {
  console: { confirmTitle: 'Run the following commands?' },
  lang: { read: 'read', write: 'write', danger: 'confirm', forbidden: 'blocked' },
  kind: { string: 'String', hash: 'Hash', list: 'List', set: 'Set', zset: 'Sorted set', stream: 'Stream', json: 'JSON', other: '{type}' },
  key: {
    setTtl: 'Set expiration', ttlSeconds: 'Expire after (seconds)', persist: 'Never expire', badTtl: 'Expiration must be a positive number of seconds, or -1 for never', noExpire: 'No expiration',
    encoding: 'Encoding', memory: 'Memory', length: 'Length', rename: 'Rename', renameTitle: 'Rename key', newName: 'New key name',
    delete: 'Delete key', deleteTitle: 'Delete key "{name}"?', deleteHint: 'The key and all of its contents will be deleted. This cannot be undone.', typeToConfirm: 'Type the key name to confirm:',
    deleted: 'Deleted "{name}"', deleteFailed: 'Delete failed', gone: 'This key does not exist (it may have been deleted or expired)',
    otherType: 'Keys of type {type} cannot be edited here. Use the console and the commands of its module.',
  },
  string: {
    text: 'Text', hex: 'Hex', image: 'Image', format: 'Format', minify: 'Minify', tree: 'Tree view', wrap: 'Wrap lines',
    bytes: '{n} bytes', binary: 'binary', partial: 'Only the first {n} of {total} is loaded. Load the full value to edit.', loadFull: 'Load full value',
    loadToPreview: 'Load the full value to preview', revert: 'Revert', save: 'Save', badHex: 'Invalid hex (pairs of 0-9, A-F)',
    notText: 'These bytes are not valid UTF-8 text and can only be edited as hex', badJson: 'Invalid JSON: {err}',
  },
  json: {
    tree: 'Tree', text: 'Text', partial: 'The document is large and only partly loaded. Load the full value to edit.', badJson: 'Invalid JSON: {err}',
    dupKey: 'Field "{name}" already exists', badNumber: 'Not a valid number', type: 'Type', addField: 'Add field', addItem: 'Add item', remove: 'Remove',
    kinds: { object: 'object', array: 'array', string: 'string', number: 'number', boolean: 'boolean', null: 'null' },
  },
  table: {
    filterField: 'Field pattern', filterMember: 'Member pattern', filterPh: 'user*', filterHelp: 'Matched with Redis glob rules (* ? [abc]); text without wildcards matches as "contains".',
    idAsc: 'Oldest first', idDesc: 'Newest first', scoreAsc: 'Score ascending', scoreDesc: 'Score descending',
    pushHead: 'Push to head', pushTail: 'Push to tail', element: 'Element', addEntry: 'Add entry', deleteEntries: 'Delete selected entries',
    deleteEntriesTitle: 'Delete {n} selected entries?', entryId: 'Entry ID', entryIdPh: '* to auto-generate', field: 'Field', value: 'Value', addField: 'Add field',
    pageSize: 'Rows per page',
  },
  groups: {
    title: 'Consumer groups', create: 'New consumer group', destroy: 'Delete consumer group', destroyTitle: 'Delete consumer group "{name}"?', destroyHint: 'Its pending messages and consumers are deleted too. This cannot be undone.',
    empty: 'No consumer groups', pending: 'Pending', consumers: 'Consumers', lag: 'Lag', entriesRead: 'Read', lastId: 'Last delivered ID', noConsumers: 'No consumers',
    idle: 'Idle', name: 'Group name', startId: 'Start ID', startIdHelp: '$ receives only new entries; 0 starts from the first entry.',
  },
  newKey: {
    title: 'New key in {db}', name: 'Key name', type: 'Type', value: 'Value', linesPh: 'One element per line', memberPh: 'Member', scorePh: 'Score',
    fieldPh: 'Field', valuePh: 'Value', addRow: 'Add row', ttl: 'Expire after (seconds)', ttlPh: 'Leave empty to never expire', create: 'Create', created: 'Created "{name}"',
    needName: 'Enter a key name', needValue: 'Enter a value', needField: 'Field names cannot be empty', badScore: 'Scores must be numbers', badJson: 'Invalid JSON',
  },
  deleteKeys: {
    title: 'Delete keys in {db} by pattern', pattern: 'Key pattern', patternPh: 'user:*', scan: 'Count matches', count: '{n} keys match', none: 'No keys match',
    confirm: 'Type the number of matches ({n}) to delete them:', run: 'Delete', done: 'Matching keys deleted', needPattern: 'Enter a key pattern',
  },
  flush: { title: 'Flush {db}?', keys: '{db} has {n} keys. Flushing cannot be undone.', confirm: 'Type "{db}" to confirm:', run: 'Flush', done: '{db} flushed' },
  bigkeys: {
    db: 'Database', type: 'Type', allTypes: 'All types', pattern: 'Key pattern', top: 'Top N', samples: 'Samples',
    samplesHelp: 'Number of elements MEMORY USAGE samples to estimate collection sizes; 0 measures everything (slow for big keys).',
    start: 'Start scan', rescan: 'Scan again', cancel: 'Cancel', scanned: 'Scanned {n} / {total}',
    state: { idle: 'Not scanned yet', running: 'Scanning', done: 'Done', canceled: 'Canceled', error: 'Failed' },
    byType: 'By type', keysN: '{n} keys', key: 'Key', bytes: 'Memory', length: 'Elements', node: 'Node', empty: 'No keys found',
  },
  slow: { reset: 'Clear slow log', resetTitle: 'Clear the slow log?', resetHint: 'All slow log entries on the server are removed (SLOWLOG RESET).', resetDone: 'Slow log cleared', empty: 'No slow log entries' },
  backup: {
    method: { lemi: 'Lemi key package (DUMP)', commands: 'Command text' },
    methodHelp: {
      lemi: 'Scans each database and stores every key as its DUMP payload, remaining TTL and type (.lemiredis). Restoring to an older server rebuilds keys by type automatically.',
      commands: 'Writes every key as SET, HSET, RPUSH… plus PEXPIRE commands (.redis): readable, and runnable with redis-cli.',
    },
    restore: { lemi: 'RESTORE', commands: 'Run command text' },
    verifyConnHelp: 'Redis backups are verified by restoring them into an empty logical database on this connection and comparing key counts and content hashes; the restored keys are deleted afterwards. The whole workspace shares one Redis verification connection; use a test server.',
  },
}
