export default {
  export: '导出', import: '导入', design: '设计表', ddl: '查看 DDL', pendingBlocked: '表格里有 {n} 处修改还没提交，先提交或撤销后再改条件',
  submit: '提交', revertAll: '撤销全部修改', previewSQL: '查看将执行的 SQL', filters: '筛选', readOnly: '只读', openConsole: '在控制台打开',
  wherePh: "例如 status = 'paid' AND amount > 100，回车生效", rows: '行', total: '共 {n} 行', count: '统计总行数', pending: '{n} 处修改未提交',
  prev: '上一页', next: '下一页', discardTitle: '放弃未提交的修改？', discardHint: '有 {n} 处修改还没提交，重新加载会丢掉它们。', discard: '放弃并重新加载',
  prodTitle: '提交到生产库？', prodHint: '「{name}」标记为生产环境，将执行 {n} 处修改。', applyFailed: '第 {n} 处修改失败，全部已撤销：{err}', applied: '已提交 {n} 处修改',
  // 非关系库
  previewCmd: '查看将执行的命令', nonAtomic: '这些修改不在同一事务里：中途失败时，已执行的部分不会撤销。',
  applyFailedPartial: '第 {n} 处修改失败，前 {applied} 处已生效、不会撤销：{err}', applyFailedNone: '第 {n} 处修改失败，没有修改生效：{err}',
  kw: { filter: '过滤器', sort: '排序', projection: '投影', query: '查询' },
  examplePh: '例如 {example}，回车生效', exampleShort: '例如 {example}', esWherePh: 'Query DSL（JSON）或 query string，例如 {example}',
  key: { ttl: 'TTL', noExpire: '永不过期', seconds: '{n} 秒', encoding: '编码', memory: '内存', length: '长度' },
}
