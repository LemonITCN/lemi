export default {
  title: 'Databases', newConnection: 'New connection', filter: 'Filter connections and objects', empty: 'No connections yet', refresh: 'Refresh',
  tables: 'Tables', views: 'Views', procedures: 'Procedures', functions: 'Functions', triggers: 'Triggers', events: 'Events',
  newConsole: 'New query console', openData: 'Open data', copyName: 'Copy name', test: 'Test connection',
  testOk: 'Connected: {product} {version} in {ms} ms', deleteTitle: 'Delete connection “{name}”?', deleteHint: 'Only the saved configuration in Lemi is removed; the database itself is not touched. Backup plans and history of this connection are removed too.',
  env: { prod: 'Prod', test: 'Test', dev: 'Dev' },
  loadMore: 'Load more',
  group: {
    collections: 'Collections', system: 'System collections', gridfs: 'GridFS buckets', indexes: 'Indices', datastreams: 'Data streams', aliases: 'Aliases', templates: 'Index templates', keys: 'Keys',
    schemas: 'Schemas', databases: 'Databases', sequences: 'Sequences', types: 'Types', extensions: 'Extensions', matviews: 'Materialized views', partitions: 'Partitions', roles: 'Roles', users: 'Users',
  },
  act: {
    data: 'Open data', console: 'New query console', ddl: 'View definition', design: 'View structure', indexes: 'Indexes', mapping: 'Mapping', settings: 'Settings', stats: 'Statistics',
    export: 'Export data…', import: 'Import data…', new_table: 'New table…', new_collection: 'New collection…', new_key: 'New key…', new_index: 'New index…', create_database: 'New database…',
    rename: 'Rename…', ttl: 'Set expiry…', monitor: 'Server monitor', users: 'Users & privileges', backup: 'Backup plans', copy_name: 'Copy name', refresh: 'Refresh',
    truncate: 'Empty…', delete_keys: 'Delete keys by pattern…', flush: 'Flush database…', drop: 'Delete…', drop_database: 'Drop database…',
  },
  actTitle: {
    new_table: 'New table in “{name}”', new_collection: 'New collection in “{name}”', new_key: 'New key in “{name}”', new_index: 'New index', create_database: 'New database',
    rename: 'Rename “{name}”', ttl: 'Set expiry of “{name}”', truncate: 'Empty “{name}”?', delete_keys: 'Delete matching keys under “{name}”?', flush: 'Flush “{name}”?',
    drop: 'Delete “{name}”?', drop_database: 'Drop database “{name}”?',
  },
  actField: { new_name: 'New name', name: 'Name', body: 'Definition (JSON)', type: 'Type', value: 'Value', ttl: 'Expiry (seconds, -1 for never)', pattern: 'Key pattern (blank for all keys in this folder)' },
  actFieldBad: '“{field}” is missing or invalid', actPreview: 'Preview', actRun: 'Run', actTypeName: 'Type “{name}” to confirm:', actCount: '{n} objects affected',
  actNothing: 'Nothing to do', actFailed: 'Step {n} failed ({applied} earlier steps were applied): {err}', actDone: 'Done: {name}',
  actProdHint: '“{conn}” is marked as production. Run this operation?',
}
