package studio

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

type scriptStatement struct {
	number, line int
	offset       int64
	verb         string
	ddl, danger  bool
	text         string
}

// Lex incrementally. The lexer handles boundaries, not server-specific SQL
// semantics. Reject unsupported client syntax before opening a connection.
type scriptScanner struct {
	in                *bufio.Reader
	pg                bool
	offset            int64
	line              int
	cr, content, keep bool
	buf               []byte
	err               error
}

func (s *scriptScanner) fail(msg string) {
	if s.err == nil || errors.Is(s.err, io.EOF) {
		s.err = fmt.Errorf("第 %d 行，%s", s.line, msg)
	}
}
func (s *scriptScanner) peek() byte {
	b, _ := s.in.Peek(1)
	if len(b) == 0 {
		return 0
	}
	return b[0]
}
func (s *scriptScanner) at(prefix string) bool {
	b, _ := s.in.Peek(len(prefix))
	return string(b) == prefix
}
func scriptSpace(b byte) bool {
	return b == ' ' || b == '\r' || b == '\n' || b == '\t' || b == '\f' || b == '\v'
}
func scriptLetter(b byte) bool { return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }
func scriptDigit(b byte) bool  { return b >= '0' && b <= '9' }

func (s *scriptScanner) take() rune {
	if s.err != nil {
		return 0
	}
	c, n, err := s.in.ReadRune()
	if err != nil {
		s.err = err
		return 0
	}
	if c == 0 || c == utf8.RuneError && n == 1 {
		s.fail("只支持不含 NUL 字符的 UTF-8 文件")
		return 0
	}
	if s.keep {
		if len(s.buf)+n > largeStatementLimit+1 {
			s.fail("单条 SQL 超过 1 MiB，请拆分长语句")
			return 0
		}
		s.buf = utf8.AppendRune(s.buf, c)
	}
	s.offset += int64(n)
	if c == '\r' || c == '\n' {
		if c == '\r' || !s.cr {
			s.line++
		}
		s.content = false
	} else if c > 127 || !scriptSpace(byte(c)) {
		s.content = true
	}
	s.cr = c == '\r'
	return c
}

func (s *scriptScanner) comment() bool {
	if s.at("--") || !s.pg && s.peek() == '#' {
		if s.take() == '-' {
			s.take()
			if !s.pg && s.peek() != 0 && !scriptSpace(s.peek()) {
				s.fail("MySQL 的 -- 注释后需要空白字符")
				return true
			}
		}
		for s.err == nil {
			if c := s.take(); c == '\n' || c == '\r' {
				break
			}
		}
		return true
	}
	if !s.at("/*") {
		return false
	}
	s.take()
	s.take()
	if s.peek() == '!' || s.at("M!") || s.at("m!") || s.at("T!") {
		s.fail("不支持可执行条件注释，请先转换为普通 SQL")
		return true
	}
	for depth := 1; depth > 0 && s.err == nil; {
		switch {
		case s.at("/*"):
			if !s.pg || depth >= 32 {
				s.fail("不支持当前嵌套注释")
				break
			}
			s.take()
			s.take()
			depth++
		case s.at("*/"):
			s.take()
			s.take()
			depth--
		default:
			s.take()
		}
	}
	if s.err == io.EOF {
		s.fail("块注释未闭合")
	}
	return true
}

func (s *scriptScanner) quote(mark rune, escapeString bool) {
	for s.err == nil {
		ch := s.take()
		if ch == '\\' && (mark == '\'' || mark == '"' && !s.pg) {
			if escapeString || s.peek() == '\\' {
				s.take()
				continue
			}
			if s.peek() == byte(mark) {
				s.fail("反斜线转义引号依赖会话模式，请使用双写引号或 PostgreSQL 的 E 字符串")
				return
			}
		}
		if ch == mark {
			if s.peek() != byte(mark) {
				return
			}
			s.take()
		}
	}
	if s.err == io.EOF {
		s.fail("字符串或标识符引号未闭合")
	}
}

func (s *scriptScanner) dollar() {
	start := len(s.buf) - 1
	for i := 0; s.err == nil; i++ {
		b := s.peek()
		if b == '$' {
			s.take()
			break
		}
		if i >= 126 || !scriptLetter(b) && !(i > 0 && scriptDigit(b)) {
			s.fail("无法确定 PostgreSQL 美元引号边界或存在参数占位符")
			return
		}
		s.take()
	}
	tag := string(s.buf[start:])
	for s.err == nil {
		if s.peek() == '$' && s.at(tag) {
			for range len(tag) {
				s.take()
			}
			return
		}
		s.take()
	}
	if s.err == io.EOF {
		s.fail("美元引号未闭合")
	}
}

func scriptClassify(words [3]string, pg bool, item *scriptStatement) error {
	item.verb = words[0]
	switch words[0] {
	case "INSERT":
		return nil
	case "UPDATE", "DELETE":
		item.danger = true
		return nil
	case "SELECT":
		// Stored functions can have side effects even in SELECT.
		item.danger = true
		return nil
	case "REPLACE":
		if !pg {
			item.danger = true
			return nil
		}
	case "CREATE", "ALTER", "DROP":
		if words[1] == "TABLE" || words[1] == "INDEX" ||
			words[0] == "CREATE" && words[1] == "UNIQUE" && words[2] == "INDEX" {
			item.danger = true
			item.ddl = true
			return nil
		}
	case "TRUNCATE":
		item.danger = true
		item.ddl = true
		return nil
	case "COMMIT", "ROLLBACK", "START", "END", "BEGIN", "SAVEPOINT", "RELEASE", "ABORT", "XA":
		return errors.New("脚本不能控制事务，批次由工具管理")
	case "USE", "SET", "RESET", "COPY", "LOAD", "SOURCE", "DELIMITER", "GO", "DO", "CALL", "PREPARE", "EXECUTE":
		return errors.New("不支持切库、客户端指令、会话设置、装载命令或过程调用")
	}
	return errors.New("只支持普通增删改、SELECT、表和索引 DDL")
}

func scanLargeSQL(input io.Reader, engine string, visit func(scriptStatement) error) error {
	if engine != "mysql" && engine != "postgresql" {
		return errors.New("脚本仅支持 MySQL 和 PostgreSQL")
	}
	s := scriptScanner{in: bufio.NewReaderSize(input, 64<<10), pg: engine == "postgresql", line: 1}
	if s.at("\ufeff") {
		s.take()
		s.content = false
	}
	number := 0
	for s.err == nil {
		// Skip leading comments without holding them in memory.
		s.keep = false
		for s.err == nil {
			b := s.peek()
			if scriptSpace(b) || b == ';' {
				s.take()
				continue
			}
			if (b == '-' || b == '/' || b == '#') && s.comment() {
				continue
			}
			break
		}
		if s.err != nil {
			break
		}
		item := scriptStatement{number: number + 1, line: s.line, offset: s.offset}
		var words [3]string
		depth, nwords := 0, 0
		s.keep = true
		s.buf = s.buf[:0]
		var escapeAt int64 = -1
		for s.err == nil {
			b := s.peek()
			if (b == '-' || b == '/' || b == '#') && s.comment() {
				continue
			}
			firstOnLine := !s.content
			start := len(s.buf)
			before := s.offset
			c := s.take()
			if c == 0 {
				break
			}
			if c == ';' {
				if depth != 0 {
					s.fail("分隔符位于未闭合的括号内")
					break
				}
				s.buf = s.buf[:start]
				break
			}
			if nwords == 0 && (c > 127 || !scriptLetter(byte(c))) {
				s.fail("无法识别语句起始位置，请移除客户端指令或自定义分隔符")
				break
			}
			switch c {
			case '\'', '"', '`':
				if c == '`' && s.pg {
					s.fail("PostgreSQL 不支持反引号标识符")
					break
				}
				s.quote(c, c == '\'' && s.pg && before == escapeAt)
			case '$':
				if !s.pg {
					s.fail("不支持自定义分隔符或变量")
					break
				}
				s.dollar()
			case ':':
				if !s.pg || s.peek() != ':' {
					s.fail("不支持客户端命令或命名参数")
					break
				}
				s.take() // PostgreSQL type cast
			case '\\', '?', '@', '\ufeff':
				s.fail("不支持客户端命令、占位符或文件中间的 BOM")
			case '(':
				depth++
			case ')':
				depth--
				if depth < 0 {
					s.fail("括号不匹配")
				}
			case '/':
				if firstOnLine || s.peek() == '/' {
					s.fail("不支持斜线分隔符")
				}
			default:
				if c < 128 && !scriptLetter(byte(c)) {
					continue
				}
				for s.err == nil {
					next := s.peek()
					if !scriptLetter(next) && !scriptDigit(next) && next < 128 && next != '$' {
						break
					}
					if next == '$' && !s.pg {
						s.fail("不支持自定义分隔符")
						break
					}
					s.take()
				}
				word := ""
				if len(s.buf)-start <= 32 {
					word = strings.ToUpper(string(s.buf[start:]))
				}
				if nwords < len(words) {
					words[nwords] = word
				}
				nwords++
				if word == "E" {
					escapeAt = s.offset
				}
				if word == "GO" {
					s.fail("不支持 GO 分隔符")
				}
				if nwords > 1 && depth == 0 && firstOnLine {
					switch word {
					case "INSERT", "DELETE", "ALTER", "CREATE", "TRUNCATE", "COMMIT", "ROLLBACK", "BEGIN", "USE",
						"COPY", "START", "PREPARE", "EXECUTE", "SOURCE", "CALL", "LOAD":
						s.fail("遇到新的命令或语句，请检查分号和客户端指令")
					}
				}
				switch word {
				case "DELIMITER", "OUTFILE", "DUMPFILE", "INFILE", "RETURNING", "CONCURRENTLY":
					s.fail("不支持自定义分隔符、外部文件、RETURNING 或并发建索引")
				case "INTO":
					if words[0] == "SELECT" {
						s.fail("不支持 SELECT INTO")
					}
				case "UPDATE", "SELECT":
					// Include INSERT ... SELECT and scalar subqueries in
					// the explicit review, as for standalone SELECT.
					item.danger = true
				}
			}
		}
		if s.err != nil && s.err != io.EOF {
			return s.err
		}
		if len(s.buf) == 0 && s.err == io.EOF {
			break
		}
		if depth != 0 {
			return fmt.Errorf("第 %d 行，括号未闭合", item.line)
		}
		if err := scriptClassify(words, s.pg, &item); err != nil {
			return fmt.Errorf("第 %d 行，%w", item.line, err)
		}
		raw := bytes.TrimSpace(s.buf)
		if len(raw) > largeStatementLimit {
			return fmt.Errorf("第 %d 行，单条语句超过 1 MiB", item.line)
		}
		item.text = string(raw)
		if len(raw) > largeScriptPacket {
			encoded, _ := json.Marshal(item.text)
			if len(encoded) > p.DatabasePayloadLimit-16384 {
				return fmt.Errorf("第 %d 行，转义后超过传输上限", item.line)
			}
		}
		number++
		if err := visit(item); err != nil {
			return err
		}
	}
	if s.err != nil && s.err != io.EOF {
		return s.err
	}
	if number == 0 {
		return errors.New("脚本中没有可执行语句")
	}
	return nil
}
