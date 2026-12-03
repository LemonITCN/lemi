import { describe, expect, it } from 'vitest'
import { actionFields, actionParams, anyMatch, childLevel, copyNameOf, defaultExpanded, filteredBy, groupKey, levelKey, menuGroups, mergeNodes, navQuery, nodeIcon, pendingLevels,
  ROOT_LEVEL, visibleRows, type LevelRef, type NavLevel, type NavNode } from './nav'

const node = (p: Partial<NavNode> & { name: string; kind: string; path: string[] }): NavNode => ({
  key: p.path.join('/'), icon: '', expandable: false, actions: [], ref: {}, ...p,
})

// MySQL 适配器的形状：根层是库，库下是带 children 的分组文件夹
const users = node({ name: 'users', kind: 'table', path: ['app', 'tables', 'users'], icon: 'table', open: 'data', comment: '用户表', ref: { db: 'app', table: 'users', type: 'table' } })
const orders = node({ name: 'orders', kind: 'table', path: ['app', 'tables', 'orders'], icon: 'table', open: 'data', ref: { db: 'app', table: 'orders', type: 'table' } })
const v1 = node({ name: 'v_users', kind: 'view', path: ['app', 'views', 'v_users'], icon: 'view', open: 'data', ref: { db: 'app', table: 'v_users', type: 'view' } })
const tables = node({ name: '表', kind: 'folder', group: 'tables', path: ['app', 'tables'], icon: 'folder', expandable: true, count: 2, children: [users, orders], ref: { db: 'app', type: 'tables' } })
const views = node({ name: '视图', kind: 'folder', group: 'views', path: ['app', 'views'], icon: 'folder', expandable: true, count: 1, children: [v1], ref: { db: 'app', type: 'views' } })
const app = node({ name: 'app', kind: 'database', path: ['app'], icon: 'database', expandable: true, size_bytes: 2048, ref: { db: 'app', type: 'database' } })
const mysqlDb = node({ name: 'mysql', kind: 'database', path: ['mysql'], icon: 'database', expandable: true, system: true, ref: { db: 'mysql', type: 'database' } })

function store(levels: [LevelRef, NavLevel][]) {
  const m = new Map(levels.map(([l, v]) => [levelKey('c1', l), v]))
  return (l: LevelRef) => m.get(levelKey('c1', l))
}

describe('可见行', () => {
  const get = store([[ROOT_LEVEL, { nodes: [app, mysqlDb], next: '' }], [childLevel(app), { nodes: [tables, views], next: '' }]])
  const exp = (open: Record<string, boolean>) => (n: NavNode) => open[n.key] ?? defaultExpanded(n)

  it('收起的库只有自己；展开后分组文件夹默认展开', () => {
    expect(visibleRows(ROOT_LEVEL, { get, expanded: exp({}) }).map((r) => r.node!.name)).toEqual(['app', 'mysql'])
    const rows = visibleRows(ROOT_LEVEL, { get, expanded: exp({ app: true }) })
    expect(rows.map((r) => `${r.depth}:${r.node!.name}`)).toEqual(['0:app', '1:表', '2:users', '2:orders', '1:视图', '2:v_users', '0:mysql'])
    expect(rows[2].level).toEqual({ path: ['app', 'tables'], catalog: '' })
  })

  it('分组文件夹可以收起', () => {
    const rows = visibleRows(ROOT_LEVEL, { get, expanded: exp({ app: true, 'app/tables': false }) })
    expect(rows.map((r) => r.node!.name)).toEqual(['app', '表', '视图', 'v_users', 'mysql'])
  })

  it('名称过滤只作用在对象上', () => {
    const rows = visibleRows(ROOT_LEVEL, { get, expanded: exp({ app: true }), filter: 'USER' })
    expect(rows.map((r) => r.node!.name)).toEqual(['app', '表', 'users', '视图', 'v_users', 'mysql'])
  })

  it('设置了默认库时根层只显示它', () => {
    expect(visibleRows(ROOT_LEVEL, { get, expanded: exp({}), onlyDatabase: 'app' }).map((r) => r.node!.name)).toEqual(['app'])
  })

  it('还有下一页时在这一层末尾加「加载更多」', () => {
    const coll = node({ name: 'c1', kind: 'collection', path: ['db', 'c1'], ref: { db: 'db', table: 'c1' } })
    const db = node({ name: 'db', kind: 'database', path: ['db'], expandable: true, ref: { db: 'db' } })
    const g = store([[ROOT_LEVEL, { nodes: [db], next: '' }], [childLevel(db), { nodes: [coll], next: '50' }]])
    const rows = visibleRows(ROOT_LEVEL, { get: g, expanded: () => true })
    expect(rows.map((r) => r.type + ':' + r.depth)).toEqual(['node:0', 'node:1', 'more:1'])
    expect(rows[2].level).toEqual({ path: ['db'], catalog: '' })
  })

  it('展开了但还没加载的层', () => {
    const inp = { get, expanded: exp({ app: true, mysql: true }) }
    expect(pendingLevels(visibleRows(ROOT_LEVEL, inp), inp).map((n) => n.name)).toEqual(['mysql'])
  })

  it('catalog 层：展开时带上节点的 ref.catalog', () => {
    const cat = node({ name: 'shop', kind: 'catalog', path: ['shop'], expandable: true, ref: { catalog: 'shop', type: 'catalog' } })
    expect(childLevel(cat)).toEqual({ path: ['shop'], catalog: 'shop' })
    expect(navQuery(childLevel(cat), { cursor: 'x' })).toBe('?path=%5B%22shop%22%5D&catalog=shop&cursor=x')
    expect(navQuery(ROOT_LEVEL)).toBe('')
  })

  it('已加载的层里有没有匹配的对象', () => {
    expect(anyMatch([{ nodes: [app], next: '' }, { nodes: [tables], next: '' }], 'order')).toBe(true)
    expect(anyMatch([{ nodes: [app], next: '' }], 'app')).toBe(false)
    expect(anyMatch([], '')).toBe(true)
  })

  // 非关系库：已展开的层按过滤条件从服务端重新取（Redis 键模式 user:* 本地按名称包含是匹配不上的）
  const k1 = node({ name: 'user:1', kind: 'key', path: ['0', '', 'user:1'], ref: { db: '0', table: 'user:1' } })
  const k2 = node({ name: 'user:2', kind: 'key', path: ['0', '', 'user:2'], ref: { db: '0', table: 'user:2' } })
  const db0 = node({ name: '0', kind: 'database', path: ['0'], expandable: true, ref: { db: '0' } })

  it('服务端按当前条件过滤过的层不再本地过滤', () => {
    const g = store([[ROOT_LEVEL, { nodes: [db0], next: '' }], [childLevel(db0), { nodes: [k1, k2], next: '', filter: 'user:*' }]])
    expect(visibleRows(ROOT_LEVEL, { get: g, expanded: () => true, filter: 'user:*' }).map((r) => r.node!.name)).toEqual(['0', 'user:1', 'user:2'])
    // 过滤框已经换了内容、新的一层还没取回来：先按名称本地过滤
    expect(visibleRows(ROOT_LEVEL, { get: g, expanded: () => true, filter: 'user:2' }).map((r) => r.node!.name)).toEqual(['0', 'user:2'])
    expect(anyMatch([{ nodes: [k1], next: '', filter: 'user:*' }], ' user:* ')).toBe(true)
    expect(anyMatch([{ nodes: [], next: '', filter: 'user:*' }], 'user:*')).toBe(false)
    expect(filteredBy({ nodes: [], next: '', filter: 'a' }, 'a')).toBe(true)
    expect(filteredBy({ nodes: [], next: '' }, '')).toBe(false)
  })

  it('加载更多：同一个文件夹的对象数按页累加', () => {
    const f1 = node({ name: 'user', kind: 'folder', path: ['0', 'user:'], expandable: true, detail: '37+' })
    const f2 = node({ name: 'user', kind: 'folder', path: ['0', 'user:'], expandable: true, count: 20 })
    const s1 = node({ name: 'session', kind: 'folder', path: ['0', 'session:'], expandable: true, detail: '3+' })
    expect(mergeNodes([f1, k1], [f2, k2], false).map((n) => [n.name, n.count, n.detail])).toEqual([['user', 57, ''], ['user:1', undefined, undefined], ['user:2', undefined, undefined]])
    expect(mergeNodes([f1], [{ ...f2, count: undefined, detail: '5+' }, s1], true).map((n) => [n.name, n.count, n.detail])).toEqual([['user', undefined, '42+'], ['session', undefined, '3+']])
    // 不是文件夹的重复节点只留第一个
    expect(mergeNodes([k1], [{ ...k1, badge: 'hash' }], false)).toEqual([k1])
  })
})

describe('图标、分组名、动作', () => {
  it('图标：服务端给的名字在图标集里就用，否则按类型', () => {
    expect(nodeIcon(users)).toBe('table')
    expect(nodeIcon(node({ name: 'c', kind: 'collection', path: ['c'], icon: 'collection' }))).toBe('collection')
    expect(nodeIcon(node({ name: 'k', kind: 'key', path: ['k'], icon: 'no-such-icon' }))).toBe('key')
    expect(nodeIcon(node({ name: 'x', kind: 'weird', path: ['x'] }))).toBe('page-empty')
  })

  it('分组名的词条键', () => {
    expect(groupKey(tables)).toBe('explorer.tables')
    expect(groupKey(node({ name: '集合', kind: 'folder', group: 'collections', path: ['a', 'c'] }))).toBe('explorer.group.collections')
    expect(groupKey(node({ name: 'user', kind: 'folder', path: ['0', 'user'] }))).toBe('')
  })

  it('菜单按分组排好，去掉不认识的词与没有权限的写操作', () => {
    const coll = node({ name: 'orders', kind: 'collection', path: ['app', 'orders'], open: 'data',
      actions: ['data', 'console', 'design', 'export', 'import', 'rename', 'truncate', 'drop', 'copy_name', 'ddl', 'bogus'] })
    // ddl（查看定义，PostgreSQL 的物化视图、序列等用）排在打开数据、控制台之后；不认识的词去掉
    expect(menuGroups(coll, { canWrite: true, canManage: true })).toEqual([['data', 'console', 'ddl'], ['design'], ['export', 'import'], ['rename'], ['copy_name'], ['truncate', 'drop']])
    expect(menuGroups(coll, { canWrite: false, canManage: false })).toEqual([['data', 'console', 'ddl'], ['design'], ['export'], ['copy_name']])
    const conn = node({ name: 'db0', kind: 'database', path: ['0'], actions: ['users', 'monitor', 'flush'] })
    expect(menuGroups(conn, { canWrite: true, canManage: false })).toEqual([['monitor'], ['flush']])
  })

  it('复制名称用完整名', () => {
    expect(copyNameOf(node({ name: 'session', kind: 'key', path: ['0', 'user', 'session'], ref: { db: '0', table: 'user:session' } }))).toBe('user:session')
    expect(copyNameOf(app)).toBe('app')
  })

  it('管理动作的参数', () => {
    const f = actionFields('rename', orders)
    expect(f).toEqual([{ key: 'new_name', type: 'text', required: true, value: 'orders' }])
    expect(actionParams(f, { new_name: ' orders2 ' })).toEqual({ new_name: 'orders2' })
    expect(() => actionParams(f, { new_name: '' })).toThrow('new_name')
    const k = actionFields('new_key', app)
    expect(actionParams(k, { name: 'a', type: 'hash', value: ' v ', ttl: '' })).toEqual({ name: 'a', type: 'hash', value: ' v ' })
    expect(actionParams(actionFields('ttl', app), { ttl: '60' })).toEqual({ ttl: 60 })
    expect(() => actionParams(actionFields('ttl', app), { ttl: 'abc' })).toThrow('ttl')
    expect(actionParams(actionFields('new_index', app), { name: 'age_1', body: '{"age": 1}' })).toEqual({ name: 'age_1', body: { age: 1 } })
    expect(() => actionParams(actionFields('new_index', app), { name: 'x', body: '{bad' })).toThrow('body')
    expect(actionFields('drop', app)).toEqual([])
  })
})
