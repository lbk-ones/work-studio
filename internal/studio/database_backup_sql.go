package studio

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

var (
	backupPGType        = regexp.MustCompile(`(?i)^(?:smallint|integer|bigint|numeric(?:\(\d+(?:,-?\d+)?\))?|real|double precision|boolean|(?:character(?: varying)?|varchar|char|bit(?: varying)?)(?:\(\d+\))?|text|bytea|date|time(?:stamp)?(?:\(\d+\))?(?: with(?:out)? time zone)?|interval|uuid|jsonb?|inet|cidr|macaddr|oid)(?:\[\])*$`)
	backupMyType        = regexp.MustCompile(`(?i)^(?:(?:(?:tiny|small|medium|big)?int(?:eger)?|year)(?:\(\d+\))?|(?:decimal|numeric|float|double|real)(?:\(\d+(?:,\d+)?\))?|(?:var)?(?:char|binary)\(\d+\)|(?:tiny|medium|long)?(?:text|blob)|timestamp(?:\(\d+\))?|date|(?:datetime|time)(?:\(\d+\))?|json|boolean|bool)(?: unsigned)?(?: zerofill)?$`)
	backupClock         = regexp.MustCompile(`(?i)^(?:current_timestamp(?:\(\d?\))?|current_date|current_time|now\(\))$`)
	backupNumeric       = regexp.MustCompile(`^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$`)
	backupPGLiteral     = regexp.MustCompile(`^'((?:[^']|'')*)'(?:::(.+))?$`)
	backupUpdateClock   = regexp.MustCompile(`(?i)^on update current_timestamp(?:\(\d?\))?$`)
	backupSimpleName    = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)
	backupSerialDefault = regexp.MustCompile(`^nextval\('(?:[^']|'')+'::regclass\)$`)
	backupMyBit         = regexp.MustCompile(`(?i)^bit\(\d+\)$`)
	backupMyAuto        = regexp.MustCompile(`(?im)^\) ENGINE=InnoDB AUTO_INCREMENT=(\d+)\b`)
	manualBackupDDL     = errors.New("该结构含自动建表不支持的属性，请先核对定义并建立同构空表")
)

func backupFieldType(engine string, column backupColumn) bool {
	if engine == "postgresql" {
		return column.Owner == "pg_catalog" && backupPGType.MatchString(column.Type)
	}
	// For an existing target, MySQL enum/set use the same textual binding.
	return backupMyType.MatchString(column.Type) || backupMyBit.MatchString(column.Type) || strings.HasPrefix(column.Type, "enum(") || strings.HasPrefix(column.Type, "set(")
}

type backupSQL struct {
	selectRows string
	insert     p.DBRequest
	fields     []string
	auto       []int
	timestamps []int
}

func (c *backupConnection) statements(table backupTable) (backupSQL, error) {
	name, quote := c.quoted(table.Name)
	var fields, expressions, marks, types []string
	var result backupSQL
	override := ""
	for _, col := range table.Columns {
		if col.Generation != "" {
			continue
		}
		if !backupFieldType(c.engine, col) {
			return result, fmt.Errorf("字段 %.80q 的类型暂不支持精确恢复", col.Name)
		}
		field := quote(col.Name)
		expr, mark := "", "?"
		if c.engine == "postgresql" {
			expr = "CAST(" + field + " AS text)"
			mark = "CAST(? AS " + col.Type + ")"
			if col.Type == "bytea" {
				expr = "pg_catalog.encode(" + field + ",'hex')"
				mark = "pg_catalog.decode(?,'hex')"
			} else if strings.HasPrefix(col.Type, "timestamp") && strings.HasSuffix(col.Type, " with time zone") {
				expr = "CAST(" + field + " AT TIME ZONE 'UTC' AS text)"
				mark = "CAST(? AS timestamp without time zone) AT TIME ZONE 'UTC'"
			}
			if col.Extra == "GENERATED ALWAYS AS IDENTITY" {
				override = " OVERRIDING SYSTEM VALUE"
			}
		} else {
			typ := strings.ToLower(col.Type)
			expr = "CAST(" + field + " AS CHAR)"
			if strings.Contains(typ, "binary") || strings.HasSuffix(typ, "blob") {
				expr = "HEX(" + field + ")"
				mark = "UNHEX(?)"
			} else if strings.HasPrefix(typ, "timestamp") {
				expr = "CAST(UNIX_TIMESTAMP(" + field + ") AS CHAR)"
				mark = "FROM_UNIXTIME(CAST(? AS DECIMAL(22,6)))"
				result.timestamps = append(result.timestamps, len(fields))
			} else if backupMyBit.MatchString(typ) {
				expr = "CAST(CAST(" + field + " AS UNSIGNED) AS CHAR)"
				mark = "CAST(? AS UNSIGNED)"
			}
			if strings.EqualFold(col.Extra, "auto_increment") {
				result.auto = append(result.auto, len(fields))
			}
		}
		fields = append(fields, field)
		expressions = append(expressions, expr+" AS "+field)
		marks = append(marks, mark)
		types = append(types, "VARCHAR")
		result.fields = append(result.fields, col.Name)
	}
	if len(fields) == 0 {
		return result, backupIncomplete
	}
	result.selectRows = "SELECT " + strings.Join(expressions, ",") + " FROM " + name
	result.insert = p.DBRequest{Action: "batch", SQL: "INSERT INTO " + name + " (" + strings.Join(fields, ",") + ")" + override + " VALUES (" + strings.Join(marks, ",") + ")", ParamTypes: types}
	if len(result.insert.SQL) > (256<<10)-4096 {
		return result, errors.New("表定义过宽，无法生成恢复语句")
	}
	return result, nil
}
func backupLiteral(value string) (string, error) {
	if strings.ContainsAny(value, "\x00\n\r\\") {
		return "", manualBackupDDL
	}
	return "'" + strings.ReplaceAll(value, "'", "''") + "'", nil
}
func backupDefault(mysql bool, f backupColumn) (string, error) {
	if f.Default == nil || f.Sequence != nil {
		return "", nil
	}
	value := *f.Default
	if mysql {
		if strings.Contains(strings.ToUpper(f.Extra), "DEFAULT_GENERATED") {
			if backupClock.MatchString(value) {
				return value, nil
			}
			return "", manualBackupDDL
		}
		return backupLiteral(value)
	}
	if backupNumeric.MatchString(value) || backupClock.MatchString(value) || value == "true" || value == "false" {
		return value, nil
	}
	match := backupPGLiteral.FindStringSubmatch(value)
	if match == nil || match[2] != "" && !backupPGType.MatchString(match[2]) {
		return "", manualBackupDDL
	}
	quoted, err := backupLiteral(strings.ReplaceAll(match[1], "''", "'"))
	if err != nil {
		return "", err
	}
	if match[2] != "" {
		quoted += "::" + match[2]
	}
	return quoted, nil
}
func (c *backupConnection) declaration(f backupColumn, quote func(string) string) (string, error) {
	mysql := c.engine == "mysql"
	if f.Generation != "" || !backupFieldType(c.engine, f) || mysql && !backupMyType.MatchString(f.Type) && !backupMyBit.MatchString(f.Type) {
		return "", manualBackupDDL
	}
	typ, extra := f.Type, f.Extra
	if !mysql {
		if f.Collation != "" {
			return "", manualBackupDDL
		}
		if f.Sequence != nil {
			if extra == "" && f.Default != nil && backupSerialDefault.MatchString(*f.Default) {
				typ = map[string]string{"smallint": "smallserial", "integer": "serial", "bigint": "bigserial"}[f.Type]
				if typ == "" {
					return "", manualBackupDDL
				}
			} else if extra == "GENERATED ALWAYS AS IDENTITY" || extra == "GENERATED BY DEFAULT AS IDENTITY" {
				typ += " " + extra
			} else {
				return "", manualBackupDDL
			}
			extra = ""
		}
		if extra != "" {
			return "", manualBackupDDL
		}
	} else {
		if f.Charset != "" {
			if !backupSimpleName.MatchString(f.Charset) {
				return "", manualBackupDDL
			}
			typ += " CHARACTER SET " + quote(f.Charset)
		}
		if f.Collation != "" {
			if !backupSimpleName.MatchString(f.Collation) {
				return "", manualBackupDDL
			}
			typ += " COLLATE " + quote(f.Collation)
		}
		extra = strings.TrimSpace(strings.TrimPrefix(extra, "DEFAULT_GENERATED"))
		if extra != "" && !strings.EqualFold(extra, "auto_increment") && !backupUpdateClock.MatchString(extra) {
			return "", manualBackupDDL
		}
	}
	text := quote(f.Name) + " " + typ
	if !f.Nullable {
		text += " NOT NULL"
	}
	d, err := backupDefault(mysql, f)
	if err != nil {
		return "", err
	}
	if d != "" {
		text += " DEFAULT " + d
	}
	if extra != "" {
		text += " " + extra
	}
	if mysql && f.Comment != "" {
		comment, err := backupLiteral(f.Comment)
		if err != nil {
			return "", err
		}
		text += " COMMENT " + comment
	}
	return text, nil
}
func keyAction(s string) bool {
	switch s {
	case "NO ACTION", "RESTRICT", "CASCADE", "SET NULL", "SET DEFAULT":
		return true
	}
	return false
}

// Build every executable statement from a small vocabulary. The encrypted
// native definition in the archive is for review only, never an input script.
func (c *backupConnection) createTable(t backupTable) ([]string, error) {
	mysql := c.engine == "mysql"
	if t.Options != "" || len(t.Checks) != 0 || mysql && !strings.EqualFold(t.Engine, "innodb") ||
		!mysql && t.Engine != "" && t.Engine != "heap" {
		return nil, manualBackupDDL
	}
	name, quote := c.quoted(t.Name)
	var lines, after []string
	for _, field := range t.Columns {
		def, err := c.declaration(field, quote)
		if err != nil {
			return nil, err
		}
		lines = append(lines, def)
		if !mysql && field.Comment != "" {
			comment, err := backupLiteral(field.Comment)
			if err != nil {
				return nil, err
			}
			after = append(after, "COMMENT ON COLUMN "+name+"."+quote(field.Name)+" IS "+comment)
		}
	}
	for _, idx := range t.Indexes {
		if !strings.EqualFold(idx.Method, "btree") || idx.Predicate != "" || idx.Comment != "" || len(idx.Parts) == 0 {
			return nil, manualBackupDDL
		}
		var columns []string
		for _, part := range idx.Parts {
			if part.Options != "" || part.Expression != "" || part.Column == "" {
				return nil, manualBackupDDL
			}
			text := quote(part.Column)
			if part.Prefix != "" {
				length, err := strconv.Atoi(part.Prefix)
				if !mysql || err != nil || length < 1 {
					return nil, manualBackupDDL
				}
				text += fmt.Sprintf("(%d)", length)
			}
			switch part.Order {
			case "", "ASC":
			case "DESC", "ASC NULLS FIRST", "DESC NULLS LAST":
				text += " " + part.Order
			default:
				return nil, manualBackupDDL
			}
			columns = append(columns, text)
		}
		args := "(" + strings.Join(columns, ", ") + ")"
		switch idx.Kind {
		case "primary", "unique":
			prefix := "CONSTRAINT " + quote(idx.Name) + " "
			if idx.Kind == "primary" {
				if mysql {
					prefix = ""
				}
				prefix += "PRIMARY KEY "
			} else {
				prefix += "UNIQUE "
			}
			lines = append(lines, prefix+args)
		case "index", "uniqueIndex":
			if mysql {
				if idx.Kind != "index" {
					return nil, manualBackupDDL
				}
				lines = append(lines, "INDEX "+quote(idx.Name)+" "+args)
			} else {
				prefix := "CREATE "
				if idx.Kind == "uniqueIndex" {
					prefix += "UNIQUE "
				}
				after = append(after, prefix+"INDEX "+quote(idx.Name)+" ON "+name+" "+args)
			}
		default:
			return nil, manualBackupDDL
		}
	}
	for _, fk := range t.ForeignKeys {
		if fk.Options != "" || !keyAction(fk.OnUpdate) || !keyAction(fk.OnDelete) || len(fk.Columns) == 0 || len(fk.Columns) != len(fk.References) {
			return nil, manualBackupDDL
		}
		match := ""
		switch fk.Match {
		case "SIMPLE", "NONE":
		case "FULL":
			match = " MATCH FULL"
		default:
			return nil, manualBackupDDL
		}
		var cols, refs []string
		for i, col := range fk.Columns {
			cols = append(cols, quote(col))
			refs = append(refs, quote(fk.References[i]))
		}
		target, _ := c.quoted(fk.Table)
		lines = append(lines, "CONSTRAINT "+quote(fk.Name)+" FOREIGN KEY ("+strings.Join(cols, ", ")+") REFERENCES "+target+
			" ("+strings.Join(refs, ", ")+")"+match+" ON UPDATE "+fk.OnUpdate+" ON DELETE "+fk.OnDelete)
	}
	text := "CREATE TABLE " + name + " (\n  " + strings.Join(lines, ",\n  ") + "\n)"
	if mysql {
		if !backupSimpleName.MatchString(t.Collation) {
			return nil, manualBackupDDL
		}
		text += " ENGINE=InnoDB COLLATE=" + quote(t.Collation)
		if t.AutoIncrement > 1 {
			text += " AUTO_INCREMENT=" + strconv.FormatUint(t.AutoIncrement, 10)
		}
	}
	if t.Comment != "" {
		comment, err := backupLiteral(t.Comment)
		if err != nil {
			return nil, err
		}
		if mysql {
			text += " COMMENT=" + comment
		} else {
			after = append(after, "COMMENT ON TABLE "+name+" IS "+comment)
		}
	}
	return append([]string{text}, after...), nil
}
func comparableBackup(t backupTable, scope string) backupTable {
	t.DDL = ""
	t.AutoIncrement = 0
	t.Columns = slices.Clone(t.Columns)
	for i, col := range t.Columns {
		if col.Sequence != nil {
			t.Columns[i].Sequence = &backupSequence{}
			t.Columns[i].Default = nil
		}
	}
	t.ForeignKeys = slices.Clone(t.ForeignKeys)
	for i, fk := range t.ForeignKeys {
		if fk.Scope == scope {
			t.ForeignKeys[i].Scope = ""
		}
	}
	return t
}
func compatibleBackup(source, target *backupTable, scope, destination string) bool {
	return target != nil && reflect.DeepEqual(comparableBackup(*source, scope), comparableBackup(*target, destination))
}
