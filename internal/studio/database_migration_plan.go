package studio

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

const (
	migrationSampleRows = 5
	migrationMaxFields  = 512
	migrationPageSize   = 500
)

type migrationPlan struct {
	sourceSQL string
	lockSQL   string
	insert    p.DBRequest
	fields    []migrationField
	names     []string
	warnings  []string
	batchSize int
	sqlite    bool
	mysqlUTC  bool
}

func migrationScope(engine string, t DatabaseRowTable) error {
	if !compareIdentifier(t.Catalog) || !compareIdentifier(t.Schema) || !compareIdentifier(t.Table) || t.Table == "" {
		return errors.New("请选择有效的数据表")
	}
	switch engine {
	case "mysql":
		if t.Catalog != "" {
			return nil
		}
	case "postgresql", "h2":
		if t.Schema != "" {
			return nil
		}
	case "sqlite":
		if t.Catalog == "main" {
			return nil
		}
	default:
		return errors.New("仅支持 MySQL、PostgreSQL、H2 和 SQLite")
	}
	return errors.New("请选择明确的数据库或模式，SQLite 仅支持 main")
}

func migrationSameTarget(left, right DatabaseProfile, req DatabaseMigrationRequest, engine string) bool {
	if engine == "sqlite" || engine == "h2" {
		// File databases cannot safely upgrade a live source read cursor
		// into a second writer on the same file, even for different tables.
		file := func(path string) string {
			path = strings.ToLower(filepath.Clean(path))
			if engine == "h2" {
				path = strings.TrimSuffix(path, ".mv.db")
			}
			return path
		}
		return left.AgentID == right.AgentID && file(left.Database) == file(right.Database)
	}
	s, d := req.Source, req.Target
	// The same loopback address on two Agents need not reach the same
	// server. Check the live server/table identity for those routes.
	if left.ID != right.ID && (left.AgentID != right.AgentID || !strings.EqualFold(left.Host, right.Host) || left.Port != right.Port) {
		return false
	}
	if engine == "mysql" {
		return strings.EqualFold(s.Catalog, d.Catalog) && strings.EqualFold(s.Table, d.Table)
	}
	return left.Database == right.Database && s.Schema == d.Schema && s.Table == d.Table
}

func migrationColumns(cols []p.DBColumn) (map[string]p.DBColumn, error) {
	result := make(map[string]p.DBColumn, len(cols))
	for _, col := range cols {
		if _, exists := result[col.Name]; exists || col.Name == "" || !compareIdentifier(col.Name) {
			return nil, errors.New("表字段名称重复或无效")
		}
		result[col.Name] = col
	}
	return result, nil
}

func migrationProjection(engine string, field migrationField, q string) string {
	switch field.fromKind {
	case "text":
		// Remove only PostgreSQL's own fixed-width padding on the
		// source. Never trim user spaces in VARCHAR or TEXT fields.
		if postgresPaddedChar(engine, migrationTypeName(field.from.Type)) {
			return "CAST(" + q + " AS text)"
		}
	case "bytes":
		switch engine {
		case "postgresql":
			return "pg_catalog.encode(" + q + ", 'hex')"
		case "h2":
			return "RAWTOHEX(" + q + ")"
		case "sqlite":
			return "CASE WHEN " + q + " IS NULL THEN NULL ELSE HEX(" + q + ") END"
		default:
			return "HEX(" + q + ")"
		}
	case "zoned":
		if engine == "mysql" {
			return "CAST(UNIX_TIMESTAMP(" + q + ") AS CHAR)"
		}
		if engine == "postgresql" {
			return "CAST((" + q + " AT TIME ZONE 'UTC') AS text)"
		}
	case "uuid":
		if engine == "h2" {
			return "CAST(" + q + " AS VARCHAR)"
		}
	case "bool":
		if engine == "mysql" {
			return "CAST(" + q + " AS UNSIGNED)"
		}
	case "date", "timestamp", "time", "json":
		if engine == "mysql" {
			return "CONVERT(" + q + " USING utf8mb4)"
		}
		if engine == "postgresql" {
			return "CAST(" + q + " AS text)"
		}
	}
	return q
}

func planDatabaseMigration(req DatabaseMigrationRequest, left, right string, src, dst []p.DBColumn) (*migrationPlan, error) {
	if err := migrationScope(left, req.Source); err != nil {
		return nil, err
	}
	if err := migrationScope(right, req.Target); err != nil {
		return nil, err
	}
	if req.Mode != "atomic" && req.Mode != "batch" {
		return nil, errors.New("请选择整次提交或逐批提交")
	}
	if req.BatchSize < 1 || req.BatchSize > 500 {
		return nil, errors.New("每批写入须为 1 至 500 行")
	}
	if len(req.Mapping) == 0 || len(req.Mapping) > migrationMaxFields {
		return nil, errors.New("请映射 1 至 512 个字段")
	}
	source, err := migrationColumns(src)
	if err != nil {
		return nil, err
	}
	target, err := migrationColumns(dst)
	if err != nil {
		return nil, err
	}
	plan := &migrationPlan{batchSize: min(req.BatchSize, 100000/len(req.Mapping)), sqlite: left == "sqlite"}
	sourceName, sq := databaseTargetName(left, "", req.Source.object())
	targetName, tq := databaseTargetName(right, "", req.Target.object())
	var project, storage, order, names, params, types []string
	var nullable, identity bool
	for _, binding := range req.Mapping {
		from, ok := source[binding.Source]
		if !ok {
			return nil, fmt.Errorf("源字段 %.128q 不存在或重复", binding.Source)
		}
		to, ok := target[binding.Target]
		if !ok {
			return nil, fmt.Errorf("目标字段 %.128q 不存在或重复", binding.Target)
		}
		field, err := planMigrationField(left, right, from, to)
		if err != nil {
			return nil, fmt.Errorf("%.128q (%s) → %.128q (%s)：%w", from.Name, from.Type, to.Name, to.Type, err)
		}
		delete(source, from.Name)
		delete(target, to.Name)
		plan.fields = append(plan.fields, field)
		plan.names = append(plan.names, to.Name)
		q := sq(from.Name)
		project = append(project, migrationProjection(left, field, q)+" AS "+q)
		if plan.sqlite {
			storage = append(storage, "typeof("+q+")")
		}
		names = append(names, tq(to.Name))
		params = append(params, field.parameter)
		types = append(types, field.bindType())
		nullable = nullable || from.Nullable && (!to.Nullable || to.PrimaryKey)
		identity = identity || to.AutoIncrement
		plan.mysqlUTC = plan.mysqlUTC || right == "mysql" && field.toKind == "zoned"
	}
	for _, col := range dst {
		if _, omitted := target[col.Name]; omitted && !col.Generated && !col.AutoIncrement && !col.Nullable && col.Default == "" {
			return nil, fmt.Errorf("目标必填字段 %.128q 缺少映射和默认值", col.Name)
		}
	}
	for _, col := range src {
		if col.PrimaryKey {
			order = append(order, sq(col.Name))
		}
	}
	plan.sourceSQL = "SELECT " + strings.Join(append(project, storage...), ", ") + " FROM " + sourceName
	if len(order) > 0 {
		plan.sourceSQL += " ORDER BY " + strings.Join(order, ", ")
	} else {
		plan.warnings = append(plan.warnings, "源表无主键，执行时样本顺序变化需重新预览。")
	}
	if nullable {
		plan.warnings = append(plan.warnings, "部分目标列不接受 NULL，传输时将逐行检查。")
	}
	if identity {
		plan.warnings = append(plan.warnings, "将显式写入自动编号，请核对主键冲突及目标序列的下一取值。")
	}
	if plan.mysqlUTC {
		plan.warnings = append(plan.warnings, "为保留 MySQL TIMESTAMP 的实际时刻，独立写连接使用 UTC。未映射字段中依赖会话时区的默认值也按 UTC 计算。")
	}
	if right == "h2" || right == "sqlite" {
		plan.warnings = append(plan.warnings, "文件库会在打开写连接前释放目标检查连接，完成后需重新选表。")
	}
	plan.lockSQL = "SELECT " + strings.Join(names, ", ") + " FROM " + targetName + " WHERE 1 = 0"
	if right == "postgresql" {
		// Match INSERT's table lock before checking the catalog. An ordinary
		// SELECT would allow CREATE TRIGGER between verification and INSERT.
		plan.lockSQL = "LOCK TABLE " + targetName + " IN ROW EXCLUSIVE MODE"
	}
	verb := "INSERT INTO "
	if right == "sqlite" {
		verb = "INSERT OR ABORT INTO "
	}
	plan.insert = p.DBRequest{Action: "batch", SQL: verb + targetName + " (" + strings.Join(names, ", ") + ") VALUES (" + strings.Join(params, ", ") + ")", ParamTypes: types, Timeout: 180}
	return plan, nil
}

func migrationDigest(values ...any) string {
	data, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	return secretHash(string(data))
}

func (plan *migrationPlan) convertRow(row []*string, number int64) ([]*string, error) {
	width := len(plan.fields)
	if len(row) != width && !plan.sqlite || plan.sqlite && len(row) != width*2 {
		return nil, fmt.Errorf("源表第 %d 行字段数量异常", number)
	}
	for i, f := range plan.fields {
		if plan.sqlite {
			want := f.fromKind
			if want == "bytes" {
				want = "blob"
			}
			if row[i] == nil {
				want = "null"
			}
			if typ := row[width+i]; typ == nil || *typ != want {
				return nil, fmt.Errorf("源表第 %d 行，字段 %.128q 的 SQLite 存储类型与声明不一致", number, f.from.Name)
			}
		}
		value, err := f.convert(row[i])
		if err != nil {
			return nil, fmt.Errorf("第 %d 行，%.128q → %.128q：%w", number, f.from.Name, f.to.Name, err)
		}
		row[i] = value
	}
	return row[:width:width], nil
}
