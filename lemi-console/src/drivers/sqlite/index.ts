// SQLite 的控制台语言：SQLite 方言的 SQL 高亮与补全（lib/cm）、与服务端一致的语句切分（lib/sqlsplit，含触发器体）、sql-formatter 格式化（按需加载）。
import { registerLanguage } from '../registry'
import { sqlLang } from '@/lib/cm'
import { splitSQL, statementAt } from '@/lib/sqlsplit'
import { quoteIdent } from '@/lib/sql'

registerLanguage('sql:sqlite', {
  sql: true,
  extension: (schema) => sqlLang('sqlite', schema),
  split: (text) => splitSQL(text, 'sqlite'),
  statementAt: (text, cursor) => statementAt(text, 'sqlite', cursor),
  format: async (text) => (await import('sql-formatter')).format(text, { language: 'sqlite', keywordCase: 'upper' }),
  example: 'SELECT * FROM users LIMIT 100;',
  browseTemplate: (table, where) => `SELECT * FROM ${quoteIdent(table, 'sqlite')}${where ? ' WHERE ' + where : ''};`,
})
