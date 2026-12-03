// Elasticsearch / OpenSearch 的控制台语言 es（docs/drivers/elasticsearch.md §5、§12）：Kibana Dev Tools 格式
// （方法 路径 一行 + 可选的 JSON 请求体，# 与 // 注释，三引号字符串），高亮与补全（lang.ts），与服务端一致的切分与格式化（devtools.ts），
// 执行前需要确认的请求（删除索引、清空、改集群设置、安全与快照写操作）。驱动特有的界面见 ui.ts。
import { registerLanguage, pickAt } from '../registry'
import { i18n } from '@/i18n'
import { browseRequest, dangerOf, formatES, splitES } from './devtools'
import { esExtension } from './lang'
import './ui'

registerLanguage('es', {
  extension: (schema) => esExtension(schema),
  split: splitES,
  statementAt: (text, cursor) => pickAt(splitES(text), text, cursor),
  format: formatES,
  danger: (stmt) => {
    const d = dangerOf(stmt)
    return d.kind ? (i18n.global.t('es.danger.' + d.kind, { target: d.target || '*' }) as string) : ''
  },
  example: 'GET _cat/indices?v',
  browseTemplate: browseRequest,
})
