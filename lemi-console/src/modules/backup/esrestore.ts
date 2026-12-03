// Elasticsearch / OpenSearch 还原向导用的对象清单（docs/drivers/elasticsearch.md §11.3）：
// 备份清单里库 _ 是索引，_data_stream、_alias、_component_template、_index_template、_template 各是一类对象；
// 索引、数据流、别名可以改名（映射的键是备份里的名称），模板按原名还原，预检条目里写成 _<类型>/<名称>。

export type EsKind = 'index' | 'data_stream' | 'alias' | 'component_template' | 'index_template' | 'template'
export interface EsObject { kind: EsKind; name: string; docs: number }

const DB_KIND: Record<string, EsKind> = {
  _: 'index', _data_stream: 'data_stream', _alias: 'alias', _component_template: 'component_template', _index_template: 'index_template', _template: 'template',
}
const MAPPABLE: EsKind[] = ['index', 'data_stream', 'alias']

/** 备份清单里能改名的对象，按索引、数据流、别名排列（早期的清单只有库 _，数据流也当索引）；同名只取第一个 */
export function esMappable(manifest: any): EsObject[] {
  const out: EsObject[] = []
  const seen = new Set<string>()
  for (const kind of MAPPABLE) {
    for (const d of manifest?.databases || []) {
      if (DB_KIND[d?.Name] !== kind) continue
      for (const t of d.Tables || []) {
        if (typeof t?.Name !== 'string' || seen.has(t.Name)) continue
        seen.add(t.Name)
        out.push({ kind, name: t.Name, docs: Number(t.Rows) || 0 })
      }
    }
  }
  return out
}

/** 预检条目里的对象：模板写成 _<类型>/<名称>；其他按清单里的类型（找不到的当索引，例如改名后的目标名） */
export function esItemOf(key: string, kinds: Record<string, EsKind>): { kind: EsKind; name: string } {
  const m = /^_(component_template|index_template|template)\/([\s\S]*)$/.exec(key)
  if (m) return { kind: m[1] as EsKind, name: m[2] }
  return { kind: kinds[key] || 'index', name: key }
}
