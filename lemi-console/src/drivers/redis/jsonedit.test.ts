import { describe, expect, it } from 'vitest'
import { appendAt, convert, flatten, getAt, kindOf, parseScalar, pathId, removeAt, renameAt, setAt } from './jsonedit'

const doc = { a: 1, b: { c: [1, 2, { d: 'x' }] }, e: null }

describe('按路径读写', () => {
  it('读、写、删（不改原文档）', () => {
    expect(getAt(doc, ['b', 'c', 2, 'd'])).toBe('x')
    const d2 = setAt(doc, ['b', 'c', 0], 9) as any
    expect(d2.b.c[0]).toBe(9)
    expect(doc.b.c[0]).toBe(1)
    expect((removeAt(doc, ['b', 'c', 1]) as any).b.c).toEqual([1, { d: 'x' }])
    expect(Object.keys(removeAt(doc, ['a']) as object)).toEqual(['b', 'e'])
    expect(setAt(doc, [], 5)).toBe(5)
  })
  it('改字段名保持顺序，重名拒绝', () => {
    expect(Object.keys(renameAt(doc, ['b'], 'B') as object)).toEqual(['a', 'B', 'e'])
    expect(renameAt(doc, ['a'], 'e')).toBeNull()
  })
  it('追加字段与元素', () => {
    const r1 = appendAt(doc, [])
    expect(r1.path).toEqual(['field'])
    expect(appendAt(r1.doc, []).path).toEqual(['field2'])
    const r2 = appendAt(doc, ['b', 'c'])
    expect(r2.path).toEqual(['b', 'c', 3])
    expect((r2.doc as any).b.c).toHaveLength(4)
  })
})

describe('类型', () => {
  it('换类型尽量保留值', () => {
    expect(convert(5, 'string')).toBe('5')
    expect(convert('7', 'number')).toBe(7)
    expect(convert('x', 'number')).toBe(0)
    expect(convert({}, 'array')).toEqual([])
    expect(convert('true', 'boolean')).toBe(true)
    expect(kindOf([])).toBe('array')
  })
  it('编辑框文本按类型解析', () => {
    expect(parseScalar('number', ' 1.5 ')).toBe(1.5)
    expect(parseScalar('number', 'abc')).toBeUndefined()
    expect(parseScalar('string', ' a ')).toBe(' a ')
  })
})

describe('展平', () => {
  it('默认展开两层，可以切换', () => {
    const rows = flatten(doc, new Set())
    expect(rows.map((r) => r.id)).toEqual([pathId([]), pathId(['a']), pathId(['b']), pathId(['b', 'c']), pathId(['e'])])
    const more = flatten(doc, new Set([pathId(['b', 'c'])]))
    expect(more.some((r) => r.id === pathId(['b', 'c', 2]))).toBe(true)
    const closed = flatten(doc, new Set([pathId([])]))
    expect(closed).toHaveLength(1)
  })
})
