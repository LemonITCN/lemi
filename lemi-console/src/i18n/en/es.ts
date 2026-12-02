// Elasticsearch / OpenSearch driver UI (src/drivers/elasticsearch).
export default {
  danger: {
    delete_index: 'Deletes index “{target}”; the data cannot be recovered',
    delete_datastream: 'Deletes data stream “{target}” and all of its backing indices',
    delete_template: 'Deletes template “{target}”',
    delete_alias: 'Deletes alias “{target}”',
    delete_by_query: 'Deletes documents in “{target}” by query',
    close_index: 'Closes index “{target}”; a closed index cannot be read or written',
    cluster_settings: 'Changes cluster settings',
    security: 'Changes users, roles, or API keys',
    snapshot: 'Writes to a snapshot repository or snapshot',
  },
  menu: {
    open: 'Open index', close: 'Close index…', refresh: 'Refresh index', flush: 'Flush', forcemerge: 'Force merge…', clearCache: 'Clear cache',
    reindex: 'Reindex to…', addAlias: 'Add alias…', rollover: 'Roll over…', newTemplate: 'New index template…', editDoc: 'Edit document (JSON)', viewDoc: 'View document (JSON)',
    more: 'Index actions',
  },
  act: {
    es_open: 'Open index “{name}”', es_close: 'Close index “{name}”', es_refresh: 'Refresh index “{name}”', es_flush: 'Flush “{name}”',
    es_forcemerge: 'Force merge “{name}”', es_clear_cache: 'Clear the caches of “{name}”', es_reindex: 'Reindex “{name}” into a new index', es_add_alias: 'Add an alias to “{name}”',
    es_remove_alias: 'Remove an alias from “{name}”', es_rollover: 'Roll over “{name}”',
  },
  field: {
    dest: 'Destination index', query: 'Copy only matching documents (Query DSL, optional)', op_type: 'Write mode', max_num_segments: 'Segments after merge (optional)',
    name: 'Alias', body: 'Alias definition (JSON, optional)', opIndex: 'Overwrite documents with the same _id (index)', opCreate: 'Skip existing documents (create)',
  },
  plan: {
    title: 'Preview and run', result: 'Result', resultHint: 'This result is shown only once.', task: 'Background task {task} started; follow it under Tasks in the server monitor',
  },
  create: {
    title: 'New index', name: 'Index name', shards: 'Primary shards', replicas: 'Replicas', mappings: 'Mappings', aliases: 'Aliases (comma-separated, optional)',
    settings: 'Other settings (JSON, optional)', copyFrom: 'Copy mappings from', copyNone: 'Do not copy', nameBad: 'Use lowercase letters, digits, - _ and . only; the name cannot start with - _ +',
    jsonBad: '“{field}” is not a valid JSON object', loadMapping: 'Failed to read mappings: {err}',
  },
  template: {
    newTitle: 'New index template', editTitle: 'Edit template', name: 'Template name', kind: 'Type', index_template: 'Index template', component_template: 'Component template',
    legacy_template: 'Legacy template', body: 'Definition (JSON)', save: 'Preview changes', nameBad: 'Enter a template name', bodyBad: 'The definition is not a valid JSON object',
  },
  doc: {
    title: 'Document {id}', readOnly: 'Read-only: you cannot modify it, or the result is not editable', noChange: 'No changes', tooLarge: 'The document is too large to edit here',
    invalid: 'Not a valid JSON object', preview: 'Preview changes', submit: 'Submit', saved: 'Document saved', notObject: 'The document must be a JSON object',
  },
  st: {
    overview: 'Overview', mapping: 'Mappings', settings: 'Settings', aliases: 'Aliases', definition: 'Definition', indices: 'Indices', backing: 'Backing indices',
    health: 'Health', status: 'Status', docs: 'Documents', size: 'Total size', storage: 'Primary size', uuid: 'UUID', shards: 'Primary shards', replicas: 'Replicas',
    created: 'Created', template: 'Template', timestampField: 'Timestamp field', generation: 'Generation', writeIndex: 'Write index', filter: 'Filter', routing: 'Routing',
    kind: { index: 'Index', alias: 'Alias', datastream: 'Data stream', template: 'Template' },
    tree: 'Fields', raw: 'JSON', fieldCount: '{n} fields', noMapping: 'No mappings', type: 'Type', params: 'Parameters',
    addFields: 'Add fields', addFieldsHint: 'You can only add fields or multi-fields; the type of an existing field cannot change. Use dots for fields inside objects, e.g. address.city.',
    fieldPath: 'Field path', fieldType: 'Type', fieldParams: 'Other parameters (JSON, optional)', addRow: 'Add row', rawMode: 'Write JSON', formMode: 'Use form',
    previewChange: 'Preview changes', fieldBad: 'Row {n}: the field path or type is missing', paramsBad: 'Row {n}: the parameters are not a valid JSON object',
    noSettings: 'No settings', filterSettings: 'Filter settings', dynamic: 'Dynamic', static: 'Static: only when creating the index', edited: '{n} changes',
    addSetting: 'Add setting', settingKey: 'Setting', settingValue: 'Value', revert: 'Revert changes', settingsHint: 'Settings marked dynamic can be changed in place; the others are static.',
    noAliases: 'No aliases', addAlias: 'Add alias', removeAlias: 'Remove alias', aliasName: 'Alias', aliasFilter: 'Filter (JSON, optional)', aliasRouting: 'Routing (optional)',
    aliasWrite: 'Write index', aliasNameBad: 'Enter an alias name', notFound: 'The object does not exist or was deleted',
  },
}
