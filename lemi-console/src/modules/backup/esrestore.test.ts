import { describe, expect, it } from 'vitest'
import { esItemOf, esMappable } from './esrestore'

describe('Elasticsearch 还原向导的对象清单', () => {
  const manifest = {
    databases: [
      { Name: '_', Tables: [{ Name: 'orders', Rows: 3, Hash: 'h' }, { Name: 'users', Rows: 0, Hash: '' }] },
      { Name: '_data_stream', Tables: [{ Name: 'logs-app', Rows: 2, Hash: 'x' }] },
      { Name: '_alias', Tables: [{ Name: 'all', Rows: 0, Hash: '' }] },
      { Name: '_index_template', Tables: [{ Name: 'orders', Rows: 0, Hash: '' }] },
    ],
  }

  it('能改名的是索引、数据流与别名，模板不在其中', () => {
    expect(esMappable(manifest)).toEqual([
      { kind: 'index', name: 'orders', docs: 3 }, { kind: 'index', name: 'users', docs: 0 },
      { kind: 'data_stream', name: 'logs-app', docs: 2 }, { kind: 'alias', name: 'all', docs: 0 },
    ])
  })

  it('早期清单只有库 _；没有清单时为空', () => {
    expect(esMappable({ databases: [{ Name: '_', Tables: [{ Name: 'a', Rows: 1 }, { Name: 'logs-x', Rows: 2 }] }] }).map((o) => o.kind)).toEqual(['index', 'index'])
    expect(esMappable(undefined)).toEqual([])
    expect(esMappable({ databases: null })).toEqual([])
  })

  it('预检条目：模板带类型前缀，其他按清单里的类型', () => {
    const kinds = Object.fromEntries(esMappable(manifest).map((o) => [o.name, o.kind]))
    expect(esItemOf('_index_template/orders', kinds)).toEqual({ kind: 'index_template', name: 'orders' })
    expect(esItemOf('_component_template/a/b', kinds)).toEqual({ kind: 'component_template', name: 'a/b' })
    expect(esItemOf('_template/legacy', kinds)).toEqual({ kind: 'template', name: 'legacy' })
    expect(esItemOf('logs-app', kinds)).toEqual({ kind: 'data_stream', name: 'logs-app' })
    expect(esItemOf('all', kinds)).toEqual({ kind: 'alias', name: 'all' })
    expect(esItemOf('orders-restored', kinds)).toEqual({ kind: 'index', name: 'orders-restored' })
  })
})
