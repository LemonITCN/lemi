export default {
  doc: {
    edit: '编辑整篇文档', view: '查看整篇文档', copy: '复制为新文档', insert: '用 JSON 新增文档',
    editTitle: '编辑文档 {id}', viewTitle: '文档 {id}', insertTitle: '新增文档', format: '格式化',
    notObject: '文档必须是 JSON 对象', syntax: '第 {line} 行第 {col} 列：{msg}',
  },
  st: {
    options: '集合选项', noOptions: '没有集合选项', noChanges: '没有要执行的修改',
    optionsHint: '已有集合只能修改 expireAfterSeconds、changeStreamPreAndPostImages、固定集合的 size / max；capped、timeseries、collation、clusteredIndex 只能在建集合时设置。',
    discardHint: '结构页里还有没执行的修改，刷新会丢掉它们。',
    unique: '唯一', sparse: '稀疏', hidden: '隐藏', ttl: 'TTL（秒）', partial: '部分索引条件', more: '其他选项', autoName: '自动命名', addIndex: '新增索引',
    indexN: '第 {n} 个索引', keysOf: '{name} 的键', partialOf: '{name} 的部分索引条件', optionsOf: '{name} 的其他选项',
    required: '「{what}」不能为空', badJSON: '「{what}」不是合法的 JSON 对象', dupName: '索引名 {name} 重复', badTTL: '{name} 的 TTL 应是不小于 0 的整数',
    level: '校验级别', action: '校验失败时',
    levelOf: { strict: '插入和所有更新都检查', moderate: '只检查已经符合规则的文档', off: '不检查' },
    actionOf: { error: '拒绝写入', warn: '写入并记日志', errorAndLog: '拒绝并记日志（8.1+）' },
    prodHint: '「{name}」标记为生产库，确定执行这些结构修改吗？',
    applied: '已执行 {n} 条命令',
  },
  act: { collection: '第一个集合', options: '集合选项（JSON，可空）', indexKeys: '索引键（JSON）', indexName: '索引名（可空，自动命名）' },
  danger: {
    dropDatabase: '删除整个数据库', drop: '删除集合', dropIndex: '删除索引', deleteAll: '删除集合里的全部文档', updateAll: '修改集合里的全部文档',
    deleteDocs: '用命令删除文档', dropUser: '删除用户', dropRole: '删除角色', killOp: '终止服务器上的操作', fsyncLock: '锁住实例的写入',
    fsync: '刷盘（带 lock 时会锁住写入）', stepDown: '让主节点退位', renameDrop: '改名并覆盖已有的目标集合', renameCmd: '改集合名（可能覆盖目标集合）',
  },
}
