package dbnative

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	errCypherRead      = errors.New("仅支持单条只读 MATCH、OPTIONAL MATCH、WITH、UNWIND 或 RETURN 语句，禁止写入、过程调用、注释和外部数据源")
	errCypherPage      = errors.New("图查询会自动分页。请移除 SKIP、OFFSET、UNION 或子查询中的 LIMIT，末尾可用 LIMIT 1 至 10000")
	errCypherFunctions = errors.New("当前图查询仅支持常用内置只读函数")
	errCypherHops      = errors.New("请使用固定跳数的关系模式，或在图中逐跳展开节点")
)

// This is a deliberately narrow editor, not a general Cypher parser. The
// server also receives a read-mode transaction which is always rolled back.
// Reject ambiguous syntax instead of rewriting tokens inside quoted values.
func readCypher(raw string) (string, int, error) {
	if len(raw) > 24<<10 || !utf8.ValidString(raw) || strings.ContainsAny(raw, "\x00\\") {
		return "", 0, errCypherRead
	}
	s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), ";"))
	depth, begin, hasReturn := 0, false, false
	var expected [48]byte
	var hasEdge [len(expected)]bool
	prev := ""
	dot, quantifiable := false, false
	for i := 0; i < len(s); {
		c := s[i]
		if c == ' ' || c == '\r' || c == '\n' || c == '\t' {
			i++
			continue
		}
		if c < 32 || c >= 127 || c == ';' || c == '$' || strings.HasPrefix(s[i:], "//") || strings.HasPrefix(s[i:], "/*") {
			return "", 0, errCypherRead
		}
		// Cypher 5 can put a quantifier after the arrow or an entire
		// parenthesized path. LIMIT only bounds the result, not traversal.
		if quantifiable && (c == '*' || c == '+' || c == '{') {
			return "", 0, errCypherHops
		}
		quantifiable = false
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c >= '0' && c <= '9' {
			start := i
			for i < len(s) {
				b := s[i]
				if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' || b >= '0' && b <= '9' {
					i++
					continue
				}
				break
			}
			word := strings.ToUpper(s[start:i])
			if !begin {
				switch word {
				case "MATCH", "OPTIONAL", "RETURN", "WITH", "UNWIND":
					begin = true
				default:
					return "", 0, errCypherRead
				}
			}
			switch word {
			case "LIMIT":
				n := strings.TrimSpace(s[i:])
				cap, err := strconv.Atoi(n)
				if depth != 0 || !hasReturn || err != nil || strconv.Itoa(cap) != n || cap < 1 || cap > 10000 {
					return "", 0, errCypherPage
				}
				return strings.TrimSpace(s[:start]), cap, nil
			case "UNION", "OFFSET", "SKIP":
				return "", 0, errCypherPage
			case "USE", "CALL", "YIELD", "CREATE", "INSERT", "MERGE", "SET", "REMOVE", "DELETE", "DETACH", "FOREACH", "LOAD", "DROP", "ALTER", "SHOW", "TERMINATE", "TRANSACTIONS", "DATABASE", "GRANT", "REVOKE", "DENY", "EXECUTE", "START", "STOP", "FINISH", "CYPHER", "EXPLAIN", "PROFILE", "USING", "PERIODIC", "COMMIT", "ROLLBACK", "ENABLE", "DISABLE", "RENAME", "DEALLOCATE", "REALLOCATE":
				return "", 0, errCypherRead
			case "RETURN":
				if depth == 0 {
					hasReturn = true
				}
			}
			dot = prev == "."
			prev = word
			continue
		}
		if !begin {
			return "", 0, errCypherRead
		}
		if c == '\'' || c == '"' || c == 0x60 {
			closed := false
			for i++; i < len(s); {
				b := s[i]
				i++
				if b == c {
					if i < len(s) && s[i] == c {
						i++
						continue
					}
					closed = true
					break
				}
			}
			if !closed {
				return "", 0, errCypherRead
			}
			prev = "quoted"
			dot = false
			continue
		}
		switch c {
		case '(', '[', '{':
			if depth == len(expected) {
				return "", 0, errCypherRead
			}
			if c == '(' && (dot || !cypherFunction(prev)) {
				return "", 0, errCypherFunctions
			}
			hasEdge[depth] = c == '[' && prev == "-"
			expected[depth] = c + 2
			if c == '(' {
				expected[depth] = ')'
			}
			depth++
		case ')', ']', '}':
			if depth == 0 || expected[depth-1] != c {
				return "", 0, errCypherRead
			}
			depth--
			quantifiable = c == ')' && hasEdge[depth]
			if depth > 0 && quantifiable {
				hasEdge[depth-1] = true
			}
		case '-', '>':
			quantifiable = prev == "-" || (c == '-' && prev == "]" && hasEdge[depth])
			if depth > 0 && quantifiable {
				hasEdge[depth-1] = true
			}
		case '*':
			if depth > 0 && expected[depth-1] == ']' {
				return "", 0, errCypherHops
			}
		}
		prev = string(c)
		dot = false
		i++
	}
	if !hasReturn || depth != 0 {
		return "", 0, errCypherRead
	}
	return s, 0, nil
}

func cypherFunction(word string) bool {
	switch word {
	case "MATCH", "UNWIND", "WHERE", "IN", "AND", "OR", "NOT", "XOR", "WITH", "RETURN", "DISTINCT", "BY", "CASE", "WHEN", "THEN", "ELSE",
		"COUNT", "SUM", "AVG", "MIN", "MAX", "COLLECT", "LABELS", "TYPE", "ID", "ELEMENTID", "LENGTH", "SIZE", "KEYS", "PROPERTIES",
		"COALESCE", "HEAD", "LAST", "TAIL", "REVERSE", "TOSTRING", "TOLOWER", "TOUPPER", "TOINTEGER", "TOFLOAT", "TOBOOLEAN", "TRIM", "LTRIM", "RTRIM",
		"STARTNODE", "ENDNODE", "NODES", "RELATIONSHIPS", "ROUND", "ABS", "FLOOR", "CEIL", "REPLACE", "SPLIT", "SUBSTRING", "LEFT", "RIGHT",
		"DATE", "DATETIME", "TIMESTAMP", "DURATION", "EXISTS", "ANY", "ALL", "NONE", "SINGLE", "REDUCE", "ISEMPTY", "VALUETYPE",
		"(", ",", "=", "<", ">", "!", "-", "+", "*", "/", "%", "^", "[", "|", ":", "{":
		return true
	}
	return false
}
