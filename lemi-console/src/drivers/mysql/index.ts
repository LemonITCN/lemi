// MySQL 的控制台语言：MySQL 方言的 SQL 高亮与补全（lib/cm）、与服务端一致的语句切分（lib/sqlsplit）、sql-formatter 格式化（按需加载）。
import { registerLanguage } from '../registry'
import { sqlLang } from '@/lib/cm'
import { splitSQL, statementAt } from '@/lib/sqlsplit'
import { quoteIdent } from '@/lib/sql'

registerLanguage('sql:mysql', {
  sql: true,
  extension: (schema) => sqlLang('mysql', schema),
  split: (text) => splitSQL(text, 'mysql'),
  statementAt: (text, cursor) => statementAt(text, 'mysql', cursor),
  format: async (text) => (await import('sql-formatter')).format(text, { language: 'mysql', keywordCase: 'upper' }),
  example: 'SELECT * FROM users LIMIT 100;',
  browseTemplate: (table, where) => `SELECT * FROM ${quoteIdent(table, 'mysql')}${where ? ' WHERE ' + where : ''};`,
})
