// PostgreSQL 的控制台语言 sql:postgres：PostgreSQL 方言的 SQL 高亮与补全（lib/cm）、与服务端 internal/sqlsplit 一致的语句切分
// （美元引号、E'' 字符串、嵌套块注释、psql 元命令，共用 sqlsplit/testdata/cases.json 的 postgres 用例）、sql-formatter 的 postgresql 格式化。
// 驱动特有的界面也放在这个目录：设计器的检查约束（ChecksEditor）、执行计划树（explain.ts）。
import { registerLanguage } from '../registry'
import { sqlLang } from '@/lib/cm'
import { splitSQL, statementAt } from '@/lib/sqlsplit'
import { quoteIdent } from '@/lib/sql'

registerLanguage('sql:postgres', {
  sql: true,
  extension: (schema) => sqlLang('postgres', schema),
  split: (text) => splitSQL(text, 'postgres'),
  statementAt: (text, cursor) => statementAt(text, 'postgres', cursor),
  format: async (text) => (await import('sql-formatter')).format(text, { language: 'postgresql', keywordCase: 'upper' }),
  example: 'SELECT * FROM users LIMIT 100;',
  browseTemplate: (table, where) => `SELECT * FROM ${quoteIdent(table, 'postgres')}${where ? ' WHERE ' + where : ''} LIMIT 100;`,
})
