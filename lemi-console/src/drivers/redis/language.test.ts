import { describe, expect, it } from 'vitest'
import { EditorState } from '@codemirror/state'
import { CompletionContext } from '@codemirror/autocomplete'
import { argRole, completionSource, confirmNeeded, findCommand, itemAt, syntaxItems } from './language'
import { splitRedis } from './syntax'
import type { RedisCommandDef } from './commands'

const def = (name: string, args: string, group = 'generic'): RedisCommandDef => ({ name, args, group, kind: 'read', danger: '', summary: '', summary_en: '' })

describe('参数写法', () => {
  it('切成顶层项', () => {
    const items = syntaxItems('key field value [field value ...]')
    expect(items.map((x) => [x.text, x.optional, x.repeat])).toEqual([['key', false, false], ['field', false, false], ['value', false, false], ['[field value ...]', true, true]])
    expect(syntaxItems('key [NX | XX] [EX seconds | PX milliseconds]').map((x) => x.text)).toEqual(['key', '[NX | XX]', '[EX seconds | PX milliseconds]'])
    expect(syntaxItems('').length).toBe(0)
  })
  it('第几个参数对应哪一项', () => {
    const items = syntaxItems('key field value [field value ...]')
    expect(itemAt(items, 1)?.name).toBe('field')
    expect(itemAt(items, 3)?.name).toBe('field')
    expect(itemAt(items, 4)?.name).toBe('value')
    expect(itemAt(syntaxItems('key [key ...]'), 5)?.name).toBe('key')
    expect(itemAt(syntaxItems('key field'), 2)).toBeUndefined()
  })
  it('参数角色', () => {
    expect(argRole(def('HGET', 'key field', 'hash'), 0)).toBe('key')
    expect(argRole(def('HGET', 'key field', 'hash'), 1)).toBe('field')
    expect(argRole(def('DEL', 'key [key ...]'), 3)).toBe('key')
    expect(argRole(def('RENAME', 'key newkey'), 1)).toBe('key')
    expect(argRole(def('SET', 'key value [NX | XX]', 'string'), 1)).toBe('')
  })
})

describe('命令查找', () => {
  it('带子命令的命令', () => {
    expect(findCommand([{ value: 'config' }, { value: 'get' }])?.def.name).toBe('CONFIG GET')
    expect(findCommand([{ value: 'config' }, { value: 'get' }])?.words).toBe(2)
    expect(findCommand([{ value: 'hget' }])?.def.name).toBe('HGET')
    expect(findCommand([{ value: 'nosuch' }])).toBeUndefined()
  })
})

describe('补全', () => {
  const schema = { 'user:1': ['name', 'age'], 'user:': [] as string[] }
  function complete(doc: string, explicit = false) {
    const state = EditorState.create({ doc })
    return completionSource(schema)(new CompletionContext(state, doc.length, explicit))
  }
  it('命令名', () => {
    const r = complete('HG')
    expect(r?.from).toBe(0)
    expect(r?.options.some((o) => o.label === 'HGET')).toBe(true)
  })
  it('子命令', () => {
    const r = complete('CONFIG ')
    expect(r?.options.map((o) => o.label)).toContain('GET')
  })
  it('键名与哈希字段', () => {
    expect(complete('HGET us')?.options.map((o) => o.label)).toEqual(['user:1', 'user:'])
    expect(complete('HGET user:1 ')?.options.map((o) => o.label)).toEqual(['name', 'age'])
    expect(complete('HGET user:1 name ')).toBeNull()
  })
  it('注释与引号里不补全', () => {
    expect(complete('# HG')).toBeNull()
    expect(complete('GET "us')).toBeNull()
  })
})

describe('执行前确认', () => {
  it('必须确认的命令任何环境都问，危险提示的只在生产库问', () => {
    const ask = (text: string, prod = false) => confirmNeeded(splitRedis(text), prod)
    expect(ask('GET a\nHGETALL h')).toBeUndefined()
    const r = ask('get a\nflushdb\nconfig set maxmemory 1gb\nFLUSHDB')
    expect(r?.message.split('\n').map((l) => l.split(' ')[0] + (l.startsWith('CONFIG') ? ' SET' : ''))).toEqual(['FLUSHDB', 'CONFIG SET'])
    expect(ask('XGROUP DESTROY s g')).toBeUndefined()
    expect(ask('XGROUP DESTROY s g', true)?.message).toContain('XGROUP DESTROY')
    expect(ask('# FLUSHALL\nPING')).toBeUndefined()
  })
})
