export default {
  title: '数据库', newConnection: '新建连接', filter: '筛选连接与对象', empty: '还没有连接', refresh: '刷新',
  tables: '表', views: '视图', procedures: '存储过程', functions: '函数', triggers: '触发器', events: '事件',
  newConsole: '新建查询控制台', openData: '打开数据', copyName: '复制名称', test: '测试连接',
  testOk: '连接成功：{product} {version}，耗时 {ms} 毫秒', deleteTitle: '删除连接「{name}」？', deleteHint: '只删除 Lemi 里保存的连接配置，不会影响数据库本身。该连接的备份计划与历史也会一并删除。',
  env: { prod: '生产', test: '测试', dev: '开发' },
  loadMore: '加载更多',
  // 非关系库与 PostgreSQL 的分组文件夹（/nav 节点的 group；各驱动 Info.nav_groups 声明的分组都要有，Go 测试 TestNavGroupStrings 检查）
  group: {
    collections: '集合', system: '系统集合', gridfs: 'GridFS 桶', indexes: '索引', datastreams: '数据流', aliases: '别名', templates: '索引模板', keys: '键',
    schemas: '模式', databases: '数据库', sequences: '序列', types: '类型', extensions: '扩展', matviews: '物化视图', partitions: '分区', roles: '角色', users: '用户',
  },
  // 动作词表（docs/drivers.md §3）
  act: {
    data: '打开数据', console: '新建查询控制台', ddl: '查看定义', design: '查看结构', indexes: '索引', mapping: '映射', settings: '设置', stats: '统计',
    export: '导出数据…', import: '导入数据…', new_table: '新建表…', new_collection: '新建集合…', new_key: '新建键…', new_index: '新建索引…', create_database: '新建数据库…',
    rename: '重命名…', ttl: '设置过期时间…', monitor: '服务器监控', users: '账号与权限', backup: '备份计划', copy_name: '复制名称', refresh: '刷新',
    truncate: '清空…', delete_keys: '按模式删除键…', flush: '清空库…', drop: '删除…', drop_database: '删除数据库…',
  },
  actTitle: {
    new_table: '在「{name}」里新建表', new_collection: '在「{name}」里新建集合', new_key: '在「{name}」里新建键', new_index: '新建索引', create_database: '新建数据库',
    rename: '重命名「{name}」', ttl: '设置「{name}」的过期时间', truncate: '清空「{name}」？', delete_keys: '删除「{name}」下匹配的键？', flush: '清空「{name}」？',
    drop: '删除「{name}」？', drop_database: '删除数据库「{name}」？',
  },
  actField: { new_name: '新名称', name: '名称', body: '定义（JSON）', type: '类型', value: '值', ttl: '过期时间（秒，-1 为永不过期）', pattern: '键模式（留空为这个文件夹下的全部键）' },
  actFieldBad: '「{field}」没有填或格式不正确', actPreview: '预览', actRun: '执行', actTypeName: '输入「{name}」确认：', actCount: '将影响 {n} 个对象',
  actNothing: '没有需要执行的操作', actFailed: '第 {n} 步失败（前 {applied} 步已执行）：{err}', actDone: '已完成：{name}',
  actProdHint: '「{conn}」标记为生产环境，确定要执行这个操作吗？',
}
