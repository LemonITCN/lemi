// Redis 驱动的界面词条（src/drivers/redis）。
export default {
  console: { confirmTitle: '确认执行下列命令？' },
  lang: { read: '读', write: '写', danger: '需确认', forbidden: '禁止' },
  kind: { string: '字符串', hash: '哈希', list: '列表', set: '集合', zset: '有序集合', stream: 'Stream', json: 'JSON', other: '{type}' },
  key: {
    setTtl: '设置过期时间', ttlSeconds: '过期时间（秒）', persist: '永不过期', badTtl: '过期时间必须是正整数秒，永不过期填 -1', noExpire: '永不过期',
    encoding: '编码', memory: '内存', length: '长度', rename: '重命名', renameTitle: '重命名键', newName: '新键名',
    delete: '删除键', deleteTitle: '删除键「{name}」？', deleteHint: '键与它的全部内容会被删除，不能恢复。', typeToConfirm: '输入键名确认：',
    deleted: '已删除「{name}」', deleteFailed: '删除失败', gone: '这个键不存在（可能已被删除或过期）',
    otherType: '这种类型（{type}）不能在键视图里编辑，请在控制台里用对应模块的命令查看。',
  },
  string: {
    text: '文本', hex: '十六进制', image: '图片', format: '格式化', minify: '压缩成一行', tree: '树形查看', wrap: '自动换行',
    bytes: '{n} 字节', binary: '二进制', partial: '只加载了前 {n}，共 {total}，加载完整值后才能编辑', loadFull: '加载完整值',
    loadToPreview: '加载完整值后预览', revert: '撤销修改', save: '保存', badHex: '十六进制格式不正确（需要成对的 0-9、A-F）',
    notText: '这些字节不是合法的 UTF-8 文本，只能按十六进制编辑', badJson: 'JSON 格式不正确：{err}',
  },
  json: {
    tree: '树', text: '文本', partial: '文档较大，只加载了一部分，加载完整值后才能编辑', badJson: 'JSON 格式不正确：{err}',
    dupKey: '字段「{name}」已存在', badNumber: '不是合法的数字', type: '类型', addField: '添加字段', addItem: '添加元素', remove: '删除',
    kinds: { object: '对象', array: '数组', string: '字符串', number: '数字', boolean: '布尔', null: 'null' },
  },
  table: {
    filterField: '字段模式', filterMember: '成员模式', filterPh: 'user*', filterHelp: '按 Redis 的 glob 规则匹配（* ? [abc]），不带通配符时按包含匹配。',
    idAsc: 'ID 正序', idDesc: 'ID 倒序', scoreAsc: '分数从低到高', scoreDesc: '分数从高到低',
    pushHead: '插入到头部', pushTail: '追加到尾部', element: '元素', addEntry: '添加条目', deleteEntries: '删除选中的条目',
    deleteEntriesTitle: '删除选中的 {n} 个条目？', entryId: '条目 ID', entryIdPh: '* 为自动生成', field: '字段', value: '值', addField: '添加字段',
    pageSize: '每页条数',
  },
  groups: {
    title: '消费组', create: '新建消费组', destroy: '删除消费组', destroyTitle: '删除消费组「{name}」？', destroyHint: '组里待确认的消息与消费者会一起删除，不能恢复。',
    empty: '没有消费组', pending: '待确认', consumers: '消费者', lag: '积压', entriesRead: '已读', lastId: '最后投递的 ID', noConsumers: '没有消费者',
    idle: '空闲', name: '组名', startId: '起始 ID', startIdHelp: '$ 表示只接收之后的新条目，0 表示从第一条开始。',
  },
  newKey: {
    title: '在 {db} 里新建键', name: '键名', type: '类型', value: '值', linesPh: '每行一个元素', memberPh: '成员', scorePh: '分数',
    fieldPh: '字段', valuePh: '值', addRow: '添加一行', ttl: '过期时间（秒）', ttlPh: '留空为永不过期', create: '创建', created: '已创建「{name}」',
    needName: '请填写键名', needValue: '请填写值', needField: '字段名不能为空', badScore: '分数必须是数字', badJson: 'JSON 格式不正确',
  },
  deleteKeys: {
    title: '按模式删除 {db} 里的键', pattern: '键模式', patternPh: 'user:*', scan: '统计匹配数量', count: '匹配 {n} 个键', none: '没有匹配的键',
    confirm: '输入匹配数量 {n} 确认删除：', run: '删除', done: '已删除匹配的键', needPattern: '请填写键模式',
  },
  flush: { title: '清空 {db}？', keys: '{db} 里有 {n} 个键，清空后不能恢复。', confirm: '输入「{db}」确认：', run: '清空', done: '已清空 {db}' },
  bigkeys: {
    db: '逻辑库', type: '类型', allTypes: '全部类型', pattern: '键模式', top: '前 N 个', samples: '采样数',
    samplesHelp: 'MEMORY USAGE 估算集合类型内存时抽样的元素数，0 为全部计算（大键会很慢）。',
    start: '开始扫描', rescan: '重新扫描', cancel: '取消', scanned: '已扫描 {n} / {total}',
    state: { idle: '还没有扫描', running: '扫描中', done: '已完成', canceled: '已取消', error: '出错' },
    byType: '按类型汇总', keysN: '{n} 个键', key: '键', bytes: '内存', length: '元素数', node: '节点', empty: '没有找到键',
  },
  slow: { reset: '清空慢日志', resetTitle: '清空慢日志？', resetHint: '会清空服务器上全部慢日志记录（SLOWLOG RESET）。', resetDone: '已清空慢日志', empty: '没有慢日志记录' },
  backup: {
    method: { lemi: 'Lemi 键包（DUMP）', commands: '命令文本' },
    methodHelp: {
      lemi: '逐库扫描，每个键保存 DUMP 序列化值、剩余 TTL 与类型（.lemiredis）。还原到较旧版本的服务器时自动按类型重建。',
      commands: '每个键写成 SET、HSET、RPUSH 等命令加 PEXPIRE（.redis），可以直接阅读，也能用 redis-cli 执行。',
    },
    restore: { lemi: 'RESTORE 还原', commands: '执行命令文本' },
    verifyConnHelp: 'Redis 备份的校验会在这个连接上找一个空的逻辑库还原并比对键数与内容哈希，结束后删除还原进去的键。整个空间共用一个 Redis 校验连接，建议用一台测试服务器。',
  },
}
