// PostgreSQL 的控制台语言 sql:postgres（注册点，待 PostgreSQL 驱动负责人补全）。
// 现在：纯文本编辑，按空行分段切分（-- 开头的注释行不单独成句），没有格式化。
// 要补的：PG 方言高亮与补全（@codemirror/lang-sql 的 PostgreSQL 方言 + 结构快照）；与服务端 internal/sqlsplit 一致的切分
// （spec §8.4 的规则 + $tag$…$tag$ 美元引号、E'…' 转义字符串、:: 不是注释、嵌套块注释，见 docs/drivers.md §6），
// 并在 lemi-service/internal/sqlsplit/testdata/cases.json 里加 postgres 用例与前端共用；格式化（sql-formatter 的 postgresql）；browseTemplate。
import { registerLanguage, pickAt, splitBlocks } from '../registry'

const split = (text: string) => splitBlocks(text, ['--'])

registerLanguage('sql:postgres', {
  sql: true,
  extension: () => [],
  split,
  statementAt: (text, cursor) => pickAt(split(text), text, cursor),
  example: 'SELECT * FROM users LIMIT 100;',
})
