// Elasticsearch / OpenSearch 的控制台语言 es（注册点，待 Elasticsearch 驱动负责人补全）。
// 现在：纯文本编辑，按 Kibana Dev Tools 格式切分：以 HTTP 方法开头的行开始一条请求，之后的 JSON 体都属于它
// （# 与 // 开头的注释行跳过），没有格式化。
// 要补的：方法与路径高亮、JSON 体高亮与按映射补全字段名；与服务端完全一致的切分（见 docs/drivers.md §6）；JSON 体格式化；browseTemplate。
import { registerLanguage, pickAt, splitByLead } from '../registry'

const methodRe = /^(GET|POST|PUT|DELETE|HEAD|PATCH)\s/i
const split = (text: string) => splitByLead(text, (line) => methodRe.test(line), ['#', '//'])

registerLanguage('es', {
  extension: () => [],
  split,
  statementAt: (text, cursor) => pickAt(split(text), text, cursor),
  example: 'GET _cat/indices?v',
})
