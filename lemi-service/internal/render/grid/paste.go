package grid

import "strings"

// ParsePaste 解析从 Excel / 表格软件复制来的文本（grid.parse_paste）。
// 默认按 TSV（网页版 parseTSV：引号包住的多行单元格、"" 转义、末尾多余的空行去掉）；
// 引号外没有制表符、至少两行、且多数行（过半）的逗号数相同且不为 0 时按 CSV（RFC 4180）解析。
// 只有一行时不按 CSV 拆分（单个带逗号的值很常见，例如「Hello, world」）。
func ParsePaste(text string) [][]string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if looksCSV(text) {
		return parseDelimited(text, ',')
	}
	return parseDelimited(text, '\t')
}

// ParseTSV 按网页版 parseTSV 的规则解析 TSV。
func ParseTSV(text string) [][]string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return parseDelimited(text, '\t')
}

// parseDelimited 是 TSV 与 CSV 共用的解析：分隔符 sep，引号只在字段开头起作用，"" 为转义的引号，
// 闭合引号之后到分隔符之间的字符照常并入字段（宽松处理）。text 的换行已统一为 \n。
func parseDelimited(text string, sep rune) [][]string {
	var rows [][]string
	var row []string
	var field strings.Builder
	quoted := false
	atStart := true
	rs := []rune(text)
	for i := 0; i < len(rs); i++ {
		ch := rs[i]
		if quoted {
			if ch == '"' {
				if i+1 < len(rs) && rs[i+1] == '"' {
					field.WriteRune('"')
					i++
					continue
				}
				quoted = false
				continue
			}
			field.WriteRune(ch)
			continue
		}
		switch {
		case ch == '"' && atStart:
			quoted = true
			atStart = false
		case ch == sep:
			row = append(row, field.String())
			field.Reset()
			atStart = true
		case ch == '\n':
			row = append(row, field.String())
			rows = append(rows, row)
			row = nil
			field.Reset()
			atStart = true
		default:
			field.WriteRune(ch)
			atStart = false
		}
	}
	if field.Len() > 0 || len(row) > 0 {
		row = append(row, field.String())
		rows = append(rows, row)
	}
	// 表格软件复制会在最后多一个换行
	for len(rows) > 1 && len(rows[len(rows)-1]) == 1 && rows[len(rows)-1][0] == "" {
		rows = rows[:len(rows)-1]
	}
	if rows == nil {
		rows = [][]string{}
	}
	return rows
}

// looksCSV 判断文本是不是 CSV：按 CSV 的引号规则数每一行（记录）引号外的逗号与制表符。
func looksCSV(text string) bool {
	var counts []int
	commas, tabs := 0, 0
	quoted, atStart, nonEmpty := false, true, false
	flush := func() {
		if nonEmpty {
			counts = append(counts, commas)
		}
		commas, nonEmpty, atStart = 0, false, true
	}
	rs := []rune(text)
	for i := 0; i < len(rs); i++ {
		ch := rs[i]
		if quoted {
			if ch == '"' {
				if i+1 < len(rs) && rs[i+1] == '"' {
					i++
					continue
				}
				quoted = false
			}
			continue
		}
		switch {
		case ch == '"' && atStart:
			quoted, atStart, nonEmpty = true, false, true
		case ch == '\t':
			tabs++
			nonEmpty = true
		case ch == ',':
			commas++
			atStart, nonEmpty = true, true
		case ch == '\n':
			flush()
		default:
			atStart = false
			if ch != ' ' {
				nonEmpty = true
			}
		}
	}
	flush()
	if tabs > 0 || len(counts) < 2 {
		return false
	}
	freq := map[int]int{}
	best, bestN := 0, 0
	for _, c := range counts {
		freq[c]++
		if freq[c] > bestN || (freq[c] == bestN && c > best) {
			best, bestN = c, freq[c]
		}
	}
	return best > 0 && bestN*2 > len(counts)
}
