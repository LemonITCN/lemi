export default {
  tree: '树形', raw: '原始',
  warn: { full_scan: '全表扫描', full_index: '全索引扫描', temporary: '临时表', filesort: '文件排序' },
  stat: { key: '索引', possible_keys: '可用索引', ref: '关联', rows: '扫描行', filtered: '过滤后', cost: '代价', using_index: '覆盖索引', message: '说明',
    actual_rows: '实际行数', time: '耗时', loops: '循环', sort_key: '排序键', group_key: '分组键', removed: '过滤掉', planning: '规划耗时', execution: '执行耗时' },
}
