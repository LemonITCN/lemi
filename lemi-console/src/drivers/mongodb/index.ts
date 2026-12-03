// MongoDB（驱动 mongodb，控制台语言 mongo，docs/drivers/mongodb.md）：
//   - 控制台：JavaScript 风格的 shell 高亮与补全（lang.ts）、与服务端 mshell.Split 一致的切分（split.ts，共用 split_cases.json）、
//     格式化（format.ts，只改空白）、执行前要确认的语句（danger.ts）、文档结果默认用 JSON 视图；
//   - 驱动特有的界面（结构页、整篇文档编辑、集合菜单、管理动作的参数）见 ui.ts。
import { registerLanguage } from '../registry'
import { i18n } from '@/i18n'
import { DB_METHODS, mongoExtension } from './lang'
import { splitMongo, statementAt } from './split'
import { formatMongo } from './format'
import { dangerOf } from './danger'
import './ui'

/** 集合在 shell 里的写法：合法标识符且不与库方法重名时用 db.<集合>，否则 db.getCollection("…")。 */
export function collRef(name: string): string {
  return /^[A-Za-z_$][\w$]*$/.test(name) && !DB_METHODS.includes(name) ? `db.${name}` : `db.getCollection(${JSON.stringify(name)})`
}

registerLanguage('mongo', {
  extension: (schema) => mongoExtension(schema),
  split: splitMongo,
  statementAt,
  format: formatMongo,
  danger: (stmt) => {
    const d = dangerOf(stmt)
    return d ? (i18n.global.t('mongodb.danger.' + d) as string) : ''
  },
  example: 'db.users.find({ age: { $gt: 18 } }).limit(20)',
  browseTemplate: (table, filter) => `${collRef(table)}.find(${filter.trim() || '{}'})`,
  docView: 'json',
})
