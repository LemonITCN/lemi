import { describe, expect, it } from 'vitest'
import { familyLabel, toolPaths } from './tools'

describe('数据库工具页', () => {
  it('工具族的显示名：有词条用词条，否则用服务端的名称', () => {
    const tr = (k: string) => ({ 'backup.tools.family.postgres': 'PostgreSQL' } as Record<string, string>)[k]
    expect(familyLabel({ id: 'postgres', name: 'pg_dump' }, tr)).toBe('PostgreSQL')
    expect(familyLabel({ id: 'oracle', name: 'Data Pump' }, tr)).toBe('Data Pump')
    expect(familyLabel({ id: 'x', name: '' }, tr)).toBe('x')
  })
  it('自定义路径表单：每个程序一项，带上已保存的路径', () => {
    expect(toolPaths({ programs: ['mongodump', 'mongorestore'], custom: { mongodump: '/opt/bin/mongodump' } }))
      .toEqual({ mongodump: '/opt/bin/mongodump', mongorestore: '' })
    expect(toolPaths({ programs: ['pg_dump'] })).toEqual({ pg_dump: '' })
    expect(toolPaths(undefined)).toEqual({})
  })
})
