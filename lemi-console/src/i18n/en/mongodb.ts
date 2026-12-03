export default {
  doc: {
    edit: 'Edit whole document', view: 'View whole document', copy: 'Copy as new document', insert: 'Insert document as JSON',
    editTitle: 'Edit document {id}', viewTitle: 'Document {id}', insertTitle: 'New document', format: 'Format',
    notObject: 'The document must be a JSON object', syntax: 'Line {line}, column {col}: {msg}',
  },
  st: {
    options: 'Collection options', noOptions: 'No collection options', noChanges: 'Nothing to run',
    optionsHint: 'Existing collections can only change expireAfterSeconds, changeStreamPreAndPostImages and size / max of capped collections; capped, timeseries, collation and clusteredIndex are set when the collection is created.',
    discardHint: 'There are changes on this page that have not been run. Refreshing discards them.',
    unique: 'Unique', sparse: 'Sparse', hidden: 'Hidden', ttl: 'TTL (s)', partial: 'Partial filter', more: 'Other options', autoName: 'Automatic', addIndex: 'Add index',
    indexN: 'index #{n}', keysOf: 'keys of {name}', partialOf: 'partial filter of {name}', optionsOf: 'other options of {name}',
    required: '“{what}” is required', badJSON: '“{what}” is not a valid JSON object', dupName: 'Duplicate index name {name}', badTTL: 'TTL of {name} must be a non-negative integer',
    level: 'Validation level', action: 'On validation failure',
    levelOf: { strict: 'check inserts and all updates', moderate: 'check only documents that already pass', off: 'no checks' },
    actionOf: { error: 'reject the write', warn: 'write and log', errorAndLog: 'reject and log (8.1+)' },
    prodHint: '“{name}” is marked as production. Run these structure changes?',
    applied: '{n} commands run',
  },
  act: { collection: 'First collection', options: 'Collection options (JSON, optional)', indexKeys: 'Index keys (JSON)', indexName: 'Index name (optional)' },
  danger: {
    dropDatabase: 'Drops the whole database', drop: 'Drops a collection', dropIndex: 'Drops indexes', deleteAll: 'Deletes every document in the collection',
    updateAll: 'Updates every document in the collection', deleteDocs: 'Deletes documents with a command', dropUser: 'Drops users', dropRole: 'Drops roles',
    killOp: 'Kills an operation on the server', fsyncLock: 'Locks writes on the instance', fsync: 'Flushes to disk (locks writes with lock)',
    stepDown: 'Steps down the primary', renameDrop: 'Renames and replaces the existing target collection', renameCmd: 'Renames a collection (may replace the target)',
  },
}
