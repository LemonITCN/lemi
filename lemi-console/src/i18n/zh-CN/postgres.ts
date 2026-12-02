export default {
  designer: {
    autoIncTip: 'PostgreSQL 的自增列是 identity 列（GENERATED … AS IDENTITY）；默认值是 nextval(…) 的旧式 serial 列保持不变。',
    identity: 'Identity 方式',
    identityTip: 'BY DEFAULT：插入时可以自己给值；ALWAYS：只能由序列生成（插入时写值要 OVERRIDING SYSTEM VALUE）。',
    using: '改类型时的转换（USING）',
    usingTip: '改列类型时服务器用这个表达式把旧值转成新类型；留空表示 "列"::新类型。',
    checks: '检查约束',
    addCheck: '新增检查约束',
    noChecks: '没有检查约束',
    checkName: '约束名（可空）',
    checkExpr: '检查约束 {name} 没有填写表达式',
    inherited: '继承',
    tablespace: '表空间（留空不改）',
    restart: '自增起点',
    restartTip: '填写后把 identity 列的序列重设为这个值（serial 列用 setval）。',
    txHint: 'PostgreSQL 的结构修改是事务性的：这些语句在一个事务里执行，任何一条失败都会整体回滚。',
  },
}
