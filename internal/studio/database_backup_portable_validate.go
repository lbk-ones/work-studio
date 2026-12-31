package studio

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

var portableNamePattern = regexp.MustCompile(`^[\p{L}\p{M}\p{N}_$-]+$`)
var portableHex = regexp.MustCompile(`^[0-9a-fA-F]*$`)

func portableName(name string) bool {
	return validBackupName(name) && portableNamePattern.MatchString(name) && !strings.Contains(name, "--")
}

type portableField struct {
	nullable bool
	kind     string
	auto     bool
}
type portableCatalog struct {
	manifest *backupManifest
	fields   [][]portableField
}

func portableColumn(engine string, col backupColumn) portableField {
	kind := ""
	typ := strings.ToLower(col.Type)
	switch {
	case strings.HasSuffix(typ, "[]"):
		kind = "array"
	case typ == "bytea" || strings.Contains(typ, "binary") || strings.HasSuffix(typ, "blob"):
		kind = "hex"
	case typ == "json" || typ == "jsonb":
		kind = "json"
	case engine == "mysql" && strings.HasPrefix(typ, "timestamp"):
		kind = "timestamp"
	case engine == "mysql" && backupMyBit.MatchString(typ):
		kind = "unsigned"
	case typ == "boolean":
		kind = "bool"
	case strings.HasPrefix(typ, "bit"):
		kind = "bits"
	case !strings.HasPrefix(typ, "interval") && (strings.Contains(typ, "int") || typ == "oid" || strings.HasPrefix(typ, "year")):
		kind = "integer"
	case strings.HasPrefix(typ, "numeric") || strings.HasPrefix(typ, "decimal") || strings.HasPrefix(typ, "float") || strings.HasPrefix(typ, "double") || typ == "real":
		kind = "number"
	}
	return portableField{kind: kind, nullable: col.Nullable, auto: strings.EqualFold(col.Extra, "auto_increment")}
}
func (f portableField) accepts(v *string) bool {
	if v == nil {
		return f.nullable && !f.auto
	}
	value := *v
	if !utf8.ValidString(value) || f.auto && value == "0" {
		return false
	}
	switch f.kind {
	case "hex":
		return len(value)%2 == 0 && portableHex.MatchString(value)
	case "array":
		return (strings.HasPrefix(value, "{") || strings.HasPrefix(value, "[")) && strings.HasSuffix(value, "}")
	case "json":
		return json.Valid([]byte(value))
	case "timestamp":
		return backupNumeric.MatchString(value) && strings.Trim(value, "0.") != ""
	case "bits":
		return strings.Trim(value, "01") == ""
	case "bool":
		return value == "true" || value == "false"
	case "unsigned":
		_, err := strconv.ParseUint(value, 10, 64)
		return err == nil
	case "integer":
		if strings.HasPrefix(value, "-") {
			_, err := strconv.ParseInt(value, 10, 64)
			return err == nil
		}
		_, err := strconv.ParseUint(value, 10, 64)
		return err == nil
	case "number":
		return backupNumeric.MatchString(value) || value == "NaN" || value == "Infinity" || value == "-Infinity"
	}
	// Temporal, textual and other supported built-ins use a bound parameter.
	// The target driver validates the value and the read-back must match.
	return true
}

func (schema portableCatalog) validateRows(frame backupFrame) error {
	if frame.Table < 0 || frame.Table >= len(schema.fields) || len(frame.Rows) == 0 || len(frame.Rows) > 500 {
		return unsupportedPortable
	}
	fields := schema.fields[frame.Table]
	if len(fields)*len(frame.Rows) > 100000 {
		return unsupportedPortable
	}
	for _, row := range frame.Rows {
		if len(row) != len(fields) {
			return unsupportedPortable
		}
		for i, v := range row {
			if !fields[i].accepts(v) {
				return unsupportedPortable
			}
		}
	}
	return nil
}

// Never copy source DDL, connection metadata, original archive ids or sequence
// counters into an interchange file. Recreate a display-only definition from
// the allowlist on import. The restore path separately requires target tables.
func portableSchema(src *backupManifest, localID string) (portableCatalog, error) {
	var out portableCatalog
	importing := localID != ""
	if src == nil || src.Engine != "mysql" && src.Engine != "postgresql" || !portableName(src.Scope) ||
		len(src.Tables) < 1 || len(src.Tables) > backupTableLimit || importing && (src.ID != portableID || src.Version != "") {
		return out, unsupportedPortable
	}
	dst := &backupManifest{ID: portableID, Engine: src.Engine, Scope: src.Scope}
	if importing {
		dst.ID = localID
	}
	c := backupConnection{engine: src.Engine, scope: src.Scope}
	if c.engine == "postgresql" {
		c.schema = c.scope
	} else {
		c.catalog = c.scope
	}
	visited := map[string]map[string]bool{}
	for _, table := range src.Tables {
		if !portableName(table.Name) || visited[table.Name] != nil || len(table.Columns) < 1 || len(table.Columns) > 4096 ||
			len(table.Indexes) > 4096 || len(table.ForeignKeys) > 4096 || table.Options != "" || len(table.Checks) != 0 ||
			importing && (table.DDL != "" || table.AutoIncrement != 0) || len(table.Comment) > 16384 {
			return out, unsupportedPortable
		}
		if c.engine == "postgresql" && (table.Engine != "heap" || table.Collation != "") ||
			c.engine == "mysql" && (!strings.EqualFold(table.Engine, "InnoDB") || !backupSimpleName.MatchString(table.Collation)) {
			return out, unsupportedPortable
		}
		table.DDL = ""
		table.AutoIncrement = 0
		table.Columns = slices.Clone(table.Columns)
		names := map[string]bool{}
		var fields []portableField
		for i, col := range table.Columns {
			if col.Position != i+1 || !portableName(col.Name) || names[col.Name] || col.Generation != "" ||
				len(col.Type) > 512 || len(col.Comment) > 16384 || col.Default != nil && len(*col.Default) > 16384 ||
				!backupFieldType(c.engine, col) || c.engine == "mysql" && (col.Sequence != nil || col.Owner != "") ||
				c.engine == "postgresql" && col.Charset != "" {
				return out, unsupportedPortable
			}
			if col.Sequence != nil {
				seq := *col.Sequence
				if seq.Scope != src.Scope || !portableName(seq.Name) || seq.Next < 1 || importing && seq.Next != 1 ||
					col.Type != "smallint" && col.Type != "integer" && col.Type != "bigint" {
					return out, unsupportedPortable
				}
				seq.Next = 1
				table.Columns[i].Sequence = &seq
			}
			names[col.Name] = true
			fields = append(fields, portableColumn(c.engine, col))
		}
		keys := map[string]bool{}
		for _, idx := range table.Indexes {
			if !portableName(idx.Name) || keys[idx.Name] || len(idx.Parts) == 0 || len(idx.Parts) > len(names) {
				return out, unsupportedPortable
			}
			keys[idx.Name] = true
			for _, part := range idx.Parts {
				if !names[part.Column] {
					return out, unsupportedPortable
				}
			}
		}
		foreign := map[string]bool{}
		for _, fk := range table.ForeignKeys {
			parent := visited[fk.Table]
			if !portableName(fk.Name) || foreign[fk.Name] || fk.Scope != src.Scope || parent == nil ||
				len(fk.Columns) != len(fk.References) || len(fk.Columns) == 0 || len(fk.Columns) > len(names) {
				return out, unsupportedPortable
			}
			foreign[fk.Name] = true
			for k, name := range fk.Columns {
				if !names[name] || !parent[fk.References[k]] {
					return out, unsupportedPortable
				}
			}
		}
		if _, err := c.statements(table); err != nil {
			return out, unsupportedPortable
		}
		ddl, err := c.createTable(table)
		if err != nil {
			return out, unsupportedPortable
		}
		if importing {
			table.DDL = strings.Join(ddl, ";\n\n")
		}
		visited[table.Name] = names
		dst.Tables = append(dst.Tables, table)
		out.fields = append(out.fields, fields)
	}
	out.manifest = dst
	return out, nil
}
