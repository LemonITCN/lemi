export default {
  designer: {
    autoIncTip: 'Auto-increment columns in PostgreSQL are identity columns (GENERATED … AS IDENTITY); legacy serial columns with a nextval(…) default are kept as they are.',
    identity: 'Identity mode',
    identityTip: 'BY DEFAULT: inserts may supply their own value; ALWAYS: values come only from the sequence (inserting a value needs OVERRIDING SYSTEM VALUE).',
    using: 'Conversion when changing type (USING)',
    usingTip: 'When the column type changes the server converts old values with this expression; empty means "column"::new_type.',
    checks: 'Check constraints',
    addCheck: 'Add check constraint',
    noChecks: 'No check constraints',
    checkName: 'Constraint name (optional)',
    checkExpr: 'Check constraint {name} has no expression',
    inherited: 'Inherited',
    tablespace: 'Tablespace (leave empty to keep)',
    restart: 'Restart identity at',
    restartTip: 'Resets the identity sequence to this value (setval for serial columns).',
    txHint: 'Schema changes are transactional in PostgreSQL: these statements run in one transaction and are rolled back together if any fails.',
  },
}
