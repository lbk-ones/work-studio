package studio

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

type migrationQuery func(p.DBRequest) (p.DBResponse, error)

// Connector/J can leave DECIMAL_DIGITS null for DATETIME. Obtain the
// declared fractional precision on both the inspector and the writer.
func migrationPrecision(run migrationQuery, engine string, table DatabaseRowTable, columns []p.DBColumn) error {
	if engine != "mysql" {
		return nil
	}
	missing := map[string]int{}
	for i, col := range columns {
		switch migrationTypeName(col.Type) {
		case "TIME", "DATETIME", "TIMESTAMP":
			missing[col.Name] = i
		}
	}
	if len(missing) == 0 {
		return nil
	}
	res, err := run(p.DBRequest{Action: "query", SQL: `SELECT COLUMN_NAME,DATETIME_PRECISION
		FROM information_schema.COLUMNS WHERE CAST(TABLE_SCHEMA AS BINARY)=CAST(? AS BINARY)
		AND CAST(TABLE_NAME AS BINARY)=CAST(? AS BINARY) AND DATA_TYPE IN ('datetime','time','timestamp') LIMIT 1001`,
		Params: []*string{&table.Catalog, &table.Table}, ParamTypes: []string{"VARCHAR", "VARCHAR"}, Limit: 1000, Timeout: 30})
	if err != nil {
		return err
	}
	if !res.More && !res.Truncated && res.Cursor == "" {
		for _, row := range res.Rows {
			if len(row) != 2 || row[0] == nil || row[1] == nil {
				continue
			}
			idx, ok := missing[*row[0]]
			digits, err := strconv.Atoi(*row[1])
			if !ok || err != nil || digits < 0 || digits > 6 {
				continue
			}
			columns[idx].Scale = &digits
			delete(missing, *row[0])
		}
	}
	if len(missing) > 0 {
		return errors.New("无法确认 MySQL 目标时间字段的小数位数")
	}
	return nil
}

type migrationIdentity struct {
	ID       string
	PGParent bool
}

// Check base-table identity on the live connection. A view, unsafe storage
// engine or visible trigger can turn an append into a different operation.
func migrationRelation(run migrationQuery, engine string, table DatabaseRowTable, destination bool, sourcePG string) (migrationIdentity, error) {
	var identity migrationIdentity
	namespace := table.Schema
	var sql string
	switch engine {
	case "mysql":
		namespace = table.Catalog
		sql = `SELECT @@server_uuid, t.ENGINE, @@SESSION.sql_mode,
            (SELECT COUNT(*) FROM information_schema.TRIGGERS tr
             WHERE tr.EVENT_OBJECT_SCHEMA=t.TABLE_SCHEMA AND tr.EVENT_OBJECT_TABLE=t.TABLE_NAME AND tr.EVENT_MANIPULATION='INSERT')
            FROM information_schema.TABLES t
            WHERE CAST(t.TABLE_SCHEMA AS BINARY)=CAST(? AS BINARY)
              AND CAST(t.TABLE_NAME AS BINARY)=CAST(? AS BINARY) AND t.TABLE_TYPE='BASE TABLE'`
	case "postgresql":
		// A partitioned INSERT can run triggers on the routed leaf or write
		// to a foreign partition outside the local transaction. Inspect every
		// routing level. Ordinary inheritance does not route INSERTs.
		// Compare the source against the target's ancestors AND descendants,
		// never its siblings. Keep the result bounded to one catalog row.
		// Server start time disambiguates isolated hosts using the same
		// private IP, database name and OIDs. Unlike the local address it
		// remains stable across loopback, IPv6 and Agent routes.
		sql = `WITH RECURSIVE selected AS (
                  SELECT t.oid,t.relkind,pg_catalog.concat(
                      pg_catalog.inet_server_port(),':',pg_catalog.to_char(pg_catalog.pg_postmaster_start_time() AT TIME ZONE 'UTC','YYYYMMDDHH24MISS.US'),
                      ':',pg_catalog.current_database(),':') AS db_prefix
                  FROM pg_catalog.pg_class t JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
                  WHERE n.nspname=? AND t.relname=? AND t.relkind IN ('r','p')
              ), routes(relid) AS (
                  SELECT oid FROM selected
                  UNION ALL
                  SELECT i.inhrelid FROM pg_catalog.pg_inherits i JOIN routes r ON r.relid=i.inhparent
                  JOIN pg_catalog.pg_class parent ON parent.oid=i.inhparent AND parent.relkind='p'
              ), ancestors(relid) AS (
                  SELECT oid FROM selected
                  UNION ALL
                  SELECT i.inhparent FROM pg_catalog.pg_inherits i JOIN ancestors a ON a.relid=i.inhrelid
                  JOIN pg_catalog.pg_class parent ON parent.oid=i.inhparent AND parent.relkind='p'
              )
            SELECT t.db_prefix || t.oid::text,
                 CASE WHEN t.relkind='r' AND EXISTS (
                      SELECT 1 FROM pg_catalog.pg_inherits child WHERE child.inhparent=t.oid
                 ) THEN 'inherited' ELSE t.relkind::text END,
                 (EXISTS (SELECT 1 FROM (SELECT relid FROM routes UNION ALL SELECT relid FROM ancestors) related
                          WHERE t.db_prefix || related.relid::text = ?))::text,
                 (SELECT COUNT(*) FROM routes r JOIN pg_catalog.pg_class dest ON dest.oid=r.relid
                  WHERE dest.relkind NOT IN ('r','p') OR EXISTS (
                      SELECT 1 FROM pg_catalog.pg_trigger tr
                      WHERE tr.tgrelid=r.relid AND NOT tr.tgisinternal AND tr.tgenabled<>'D' AND (tr.tgtype & 4)<>0
                  ) OR EXISTS (
                      SELECT 1 FROM pg_catalog.pg_rewrite rw WHERE rw.ev_class=r.relid AND rw.ev_type='3'
                  ))
            FROM selected t`
	case "h2":
		sql = `SELECT t.TABLE_CATALOG,t.TABLE_TYPE,t.TABLE_SCHEMA,
            (SELECT COUNT(*) FROM INFORMATION_SCHEMA.TRIGGERS tr
             WHERE tr.EVENT_OBJECT_SCHEMA=t.TABLE_SCHEMA AND tr.EVENT_OBJECT_TABLE=t.TABLE_NAME AND tr.EVENT_MANIPULATION='INSERT')
            FROM INFORMATION_SCHEMA.TABLES t
            WHERE t.TABLE_SCHEMA=? AND t.TABLE_NAME=? AND t.TABLE_TYPE='BASE TABLE'`
	case "sqlite":
		namespace = "main"
		sql = `SELECT t.name,t.type,t.sql,
            (SELECT COUNT(*) FROM main.sqlite_schema tr WHERE tr.type='trigger' AND tr.tbl_name=t.name)
            FROM main.sqlite_schema t WHERE ?='main' AND t.name=? AND t.type='table'`
	default:
		return identity, errors.New("不支持的传输引擎")
	}
	req := p.DBRequest{Action: "query", SQL: sql, ParamTypes: []string{"VARCHAR", "VARCHAR"}, Params: []*string{&namespace, &table.Table}, Timeout: 30, Limit: 2}
	if engine == "postgresql" {
		req.ParamTypes = append(req.ParamTypes, "VARCHAR")
		req.Params = append(req.Params, &sourcePG)
	}
	r, err := run(req)
	if err != nil {
		return identity, err
	}
	if r.More || r.Cursor != "" || r.Truncated || len(r.Rows) != 1 || len(r.Rows[0]) != 4 {
		return identity, errors.New("请指定唯一、可见的基础表")
	}
	data := r.Rows[0]
	for _, cell := range data {
		if cell == nil {
			return identity, errors.New("无法确认表的类型或访问范围")
		}
	}
	if engine == "sqlite" {
		ddl := strings.ToUpper(strings.TrimSpace(*data[2]))
		if !strings.HasPrefix(ddl, "CREATE TABLE ") || strings.HasPrefix(strings.ToLower(*data[0]), "sqlite_") {
			return identity, errors.New("SQLite 仅支持普通用户表")
		}
	}
	if !destination && engine == "postgresql" && *data[1] == "inherited" {
		return identity, errors.New("PostgreSQL 普通继承父表会包含子表数据，请先明确拆分传输范围")
	}
	if destination {
		if engine == "postgresql" && *data[2] != "false" {
			return identity, errors.New("源表和目标表为同一张表或存在分区包含关系，不能重复追加")
		}
		if *data[3] != "0" {
			return identity, errors.New("目标表或分区带有可见触发器、插入规则或外部分区，请先核对副作用")
		}
		if engine == "mysql" {
			if !strings.EqualFold(*data[1], "InnoDB") {
				return identity, errors.New("MySQL 目标须为支持事务的 InnoDB 表")
			}
			if !strings.Contains(*data[2], "STRICT_TRANS_TABLES") && !strings.Contains(*data[2], "STRICT_ALL_TABLES") {
				return identity, errors.New("目标 MySQL 未启用严格模式，数据可能被静默转换")
			}
		}
	}
	// Scope is also included for engines whose server identifier is shared by
	// multiple tables. The PostgreSQL OID already identifies that relation.
	switch engine {
	case "mysql":
		identity.ID = fmt.Sprintf("%s/%s/%s", *data[0], table.Catalog, table.Table)
	case "postgresql":
		identity.ID, identity.PGParent = *data[0], *data[1] == "p"
	default:
		identity.ID = migrationDigest(data)
	}
	if identity.ID == "" {
		return identity, errors.New("无法确认基础表的身份")
	}
	return identity, nil
}
