// Elasticsearch / OpenSearch 驱动的界面文字（src/drivers/elasticsearch）。
export default {
  danger: {
    delete_index: '删除索引「{target}」，数据不可恢复',
    delete_datastream: '删除数据流「{target}」及它的全部后备索引',
    delete_template: '删除模板「{target}」',
    delete_alias: '删除别名「{target}」',
    delete_by_query: '按条件删除「{target}」里的文档',
    close_index: '关闭索引「{target}」，关闭后不能读写',
    cluster_settings: '修改集群设置',
    security: '修改用户、角色或 API Key',
    snapshot: '快照仓库或快照的写操作',
  },
  menu: {
    open: '打开索引', close: '关闭索引…', refresh: '刷新索引', flush: '落盘（flush）', forcemerge: '强制合并…', clearCache: '清除缓存',
    reindex: '重建到…', addAlias: '添加别名…', rollover: '滚动（rollover）…', newTemplate: '新建索引模板…', editDoc: '编辑文档（JSON）', viewDoc: '查看文档（JSON）',
    more: '索引操作',
  },
  act: {
    es_open: '打开索引「{name}」', es_close: '关闭索引「{name}」', es_refresh: '刷新索引「{name}」', es_flush: '落盘「{name}」',
    es_forcemerge: '强制合并「{name}」', es_clear_cache: '清除「{name}」的缓存', es_reindex: '把「{name}」重建到新索引', es_add_alias: '给「{name}」添加别名',
    es_remove_alias: '去掉「{name}」的别名', es_rollover: '滚动「{name}」',
  },
  field: {
    dest: '目标索引', query: '只复制匹配的文档（Query DSL，可选）', op_type: '写入方式', max_num_segments: '合并后的段数（可选）',
    name: '别名', body: '别名定义（JSON，可选）', opIndex: '覆盖同 _id 的文档（index）', opCreate: '跳过已存在的文档（create）',
  },
  plan: {
    title: '预览并执行', result: '执行结果', resultHint: '下面的结果只显示这一次。', task: '后台任务 {task} 已开始，进度见服务器监控的「任务」',
  },
  create: {
    title: '新建索引', name: '索引名', shards: '主分片数', replicas: '副本数', mappings: '映射（mappings）', aliases: '别名（逗号分隔，可选）',
    settings: '其他设置（JSON，可选）', copyFrom: '复制映射自', copyNone: '不复制', nameBad: '索引名只能用小写字母、数字与 - _ .，不能以 - _ + 开头',
    jsonBad: '「{field}」不是合法的 JSON 对象', loadMapping: '读取映射失败：{err}',
  },
  template: {
    newTitle: '新建索引模板', editTitle: '编辑模板', name: '模板名', kind: '类型', index_template: '索引模板', component_template: '组件模板',
    legacy_template: '旧版模板', body: '定义（JSON）', save: '预览修改', nameBad: '请填写模板名', bodyBad: '定义不是合法的 JSON 对象',
  },
  doc: {
    title: '文档 {id}', readOnly: '只读：你没有修改权限，或结果不能编辑', noChange: '没有修改', tooLarge: '文档太大，不能在这里编辑',
    invalid: '不是合法的 JSON 对象', preview: '预览修改', submit: '提交', saved: '文档已保存', notObject: '整篇文档必须是 JSON 对象',
  },
  st: {
    overview: '概览', mapping: '映射', settings: '设置', aliases: '别名', definition: '定义', indices: '指向的索引', backing: '后备索引',
    health: '健康', status: '状态', docs: '文档数', size: '总大小', storage: '主分片大小', uuid: 'UUID', shards: '主分片', replicas: '副本',
    created: '创建时间', template: '模板', timestampField: '时间字段', generation: '代数', writeIndex: '写索引', filter: '过滤条件', routing: '路由',
    kind: { index: '索引', alias: '别名', datastream: '数据流', template: '模板' },
    tree: '字段树', raw: 'JSON', fieldCount: '{n} 个字段', noMapping: '没有映射', type: '类型', params: '参数',
    addFields: '追加字段', addFieldsHint: '只能新增字段或给已有字段加多字段；已有字段的类型不能改。字段路径用点号表示对象里的字段，例如 address.city。',
    fieldPath: '字段路径', fieldType: '类型', fieldParams: '其他参数（JSON，可选）', addRow: '添加一行', rawMode: '直接写 JSON', formMode: '表格填写',
    previewChange: '预览修改', fieldBad: '第 {n} 行：字段路径或类型没有填', paramsBad: '第 {n} 行：参数不是合法的 JSON 对象',
    noSettings: '没有设置', filterSettings: '筛选设置', dynamic: '可在线修改', static: '只能在新建索引时指定', edited: '{n} 项修改',
    addSetting: '添加设置', settingKey: '设置名', settingValue: '值', revert: '撤销修改', settingsHint: '标为可在线修改的设置可以直接改值；其他是静态设置。',
    noAliases: '没有别名', addAlias: '添加别名', removeAlias: '去掉别名', aliasName: '别名', aliasFilter: '过滤条件（JSON，可选）', aliasRouting: '路由（可选）',
    aliasWrite: '作为写索引', aliasNameBad: '请填写别名', notFound: '对象不存在或已被删除',
  },
}
