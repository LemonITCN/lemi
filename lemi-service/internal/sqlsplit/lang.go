package sqlsplit

import (
	"strings"
	"sync"
)

// 按查询语言分派的语句切分（docs/drivers.md §6）。语言名就是驱动的 Info.QueryLanguage：
// sql:mysql、sql:sqlite、sql:postgres、mongo、redis、es。驱动在 init 里 RegisterLanguage 注册自己的切分器，
// 主干一律调用 SplitLang。sql:mysql 与 sql:sqlite 内置（就是本包的 Split）。

// LangSplitter 把一段查询文本切成语句。Statement 的 Text / 偏移 / 行号约定与 Split 相同：
// Text 不含分隔符与前后的注释空白，原文[StartOffset:EndOffset] == Text；只有注释与空白的片段丢弃。
type LangSplitter func(text string) []Statement

var (
	langMu    sync.RWMutex
	splitters = map[string]LangSplitter{
		"sql:mysql":  func(t string) []Statement { return Split(t, MySQL) },
		"sql:sqlite": func(t string) []Statement { return Split(t, SQLite) },
	}
)

// RegisterLanguage 注册一种语言的切分器（重复注册以后注册的为准）。
func RegisterLanguage(lang string, fn LangSplitter) {
	langMu.Lock()
	defer langMu.Unlock()
	splitters[lang] = fn
}

// Registered 语言是否注册了切分器。
func Registered(lang string) bool {
	langMu.RLock()
	defer langMu.RUnlock()
	_, ok := splitters[lang]
	return ok
}

// SplitLang 按语言切分。没有注册的 sql:<方言> 交给 Split(text, Dialect(方言))（方言实现放在本包时不必另外注册）；
// 其他没有注册的语言把整段（去掉首尾空白）作为一条语句。
func SplitLang(lang, text string) []Statement {
	langMu.RLock()
	fn := splitters[lang]
	langMu.RUnlock()
	if fn != nil {
		return fn(text)
	}
	if d, ok := strings.CutPrefix(lang, "sql:"); ok {
		return Split(text, Dialect(d))
	}
	return Whole(text)
}

// Whole 把整段文本（去掉首尾空白）作为一条语句；全是空白时返回空。
func Whole(text string) []Statement {
	start := 0
	for start < len(text) && isSpace(text[start]) {
		start++
	}
	end := len(text)
	for end > start && isSpace(text[end-1]) {
		end--
	}
	if start >= end {
		return nil
	}
	return []Statement{{Text: text[start:end], StartLine: 1 + strings.Count(text[:start], "\n"), StartOffset: int64(start), EndOffset: int64(end), Terminated: true}}
}

// Lines 一行一条语句的切分（Redis 命令等）：空行与只有空白的行丢弃，行尾的反斜杠续行（把下一行接上），
// comment 非空时以它开头（前面只有空白）的行是注释。引号内的换行不切断（单、双引号，反斜杠转义）。
func Lines(text, comment string) []Statement {
	var out []Statement
	line := 1
	i := 0
	n := len(text)
	for i < n {
		// 跳过行首空白
		for i < n && (text[i] == ' ' || text[i] == '\t' || text[i] == '\r') {
			i++
		}
		if i >= n {
			break
		}
		if text[i] == '\n' {
			i++
			line++
			continue
		}
		if comment != "" && strings.HasPrefix(text[i:], comment) {
			for i < n && text[i] != '\n' {
				i++
			}
			continue
		}
		start, startLine := i, line
		var quote byte
		for i < n {
			c := text[i]
			if quote != 0 {
				if c == '\\' && i+1 < n {
					if text[i+1] == '\n' {
						line++
					}
					i += 2
					continue
				}
				if c == quote {
					quote = 0
				} else if c == '\n' {
					line++
				}
				i++
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
				i++
				continue
			}
			if c == '\\' && i+1 < n && (text[i+1] == '\n' || (text[i+1] == '\r' && i+2 < n && text[i+2] == '\n')) {
				// 续行
				if text[i+1] == '\r' {
					i++
				}
				i += 2
				line++
				continue
			}
			if c == '\n' {
				break
			}
			i++
		}
		end := i
		for end > start && isSpace(text[end-1]) {
			end--
		}
		if end > start {
			out = append(out, Statement{Text: text[start:end], StartLine: startLine, StartOffset: int64(start), EndOffset: int64(end), Terminated: i < n})
		}
	}
	return out
}
