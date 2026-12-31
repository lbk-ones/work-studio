package studio

import (
	"context"
	"errors"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

// Each query returns the first cursor page of one catalog section. This
// keeps the normal JDBC limits, cancellation, read-only and Agent path.
// Values come exclusively from bound parameters. SQL fragments below are
// fixed per-engine constants, even for identifiers containing quotes.
func (s *Studio) DatabaseSchemaPage(ctx context.Context, sessionID, catalog, schema, section string, tables []string) (p.DBResponse, error) {
	engine, err := s.databaseInspectionEngine(sessionID)
	if err != nil {
		return p.DBResponse{}, err
	}
	req, err := schemaCompareRequest(engine, catalog, schema, section, tables)
	if err != nil {
		return p.DBResponse{}, err
	}
	read := environmentRead{catalog: catalog, schema: schema}.reader(s)
	return read(ctx, sessionID, req)
}

func schemaCompareRequest(engine, catalog, schema, section string, tables []string) (p.DBRequest, error) {
	var req p.DBRequest
	if len(tables) > 64 || section != "tables" && len(tables) == 0 {
		return req, errors.New("每批需指定 1 至 64 张表")
	}
	var query, field, scope string
	switch engine {
	case "mysql":
		query, field, scope = schemaMySQL[section], "t.table_name", catalog
	case "postgresql":
		query, field, scope = schemaPostgres[section], "t.relname", schema
	default:
		return req, errors.New("仅支持 MySQL 和 PostgreSQL 结构比较")
	}
	if query == "" {
		return req, errors.New("未知的结构比较项目")
	}
	valid := func(name string) bool {
		return name != "" && len(name) <= 512 && !strings.ContainsRune(name, 0)
	}
	if !valid(scope) {
		return req, errors.New("请明确选择数据库或模式")
	}
	bind := func(v string) {
		req.Params = append(req.Params, &v)
		req.ParamTypes = append(req.ParamTypes, "VARCHAR")
	}
	bind(scope)
	if engine == "postgresql" && catalog != "" {
		if !valid(catalog) {
			return p.DBRequest{}, errors.New("无效的数据库名")
		}
		query += " AND pg_catalog.current_database() = ?"
		bind(catalog)
	}
	if len(tables) > 0 {
		for _, table := range tables {
			if !valid(table) {
				return p.DBRequest{}, errors.New("无效的表名")
			}
			bind(table)
		}
		query += " AND " + field + " IN (?" + strings.Repeat(",?", len(tables)-1) + ")"
	}
	// The extra row is a sentinel, never a silently cut-off comparison.
	if section == "tables" {
		query += " ORDER BY 1 LIMIT 4001"
	} else {
		query += " ORDER BY 1,2,3 LIMIT 20001"
	}
	req.Action = "query"
	req.SQL = query
	req.Timeout = 30
	req.Limit = 500
	return req, nil
}

// Wire layout is consumed by schemaSnapshot.ts. A row per index/foreign
// key column avoids lossy GROUP_CONCAT limits, escaped separators and
// interleaving composite foreign keys. No user table data is read.
var schemaMySQL = map[string]string{
	"tables": `
SELECT t.table_name, IF(t.table_type='BASE TABLE','table',t.table_type),
       t.engine, t.table_collation, t.table_comment, t.create_options
  FROM information_schema.tables t
 WHERE t.table_schema=?`,
	"columns": `
SELECT t.table_name, t.column_name, t.ordinal_position, t.column_type, t.is_nullable,
       t.column_default, t.extra, t.generation_expression, t.collation_name,
       t.column_comment, t.character_set_name, NULL
  FROM information_schema.columns t
 WHERE t.table_schema=?`,
	"indexes": `
SELECT t.table_name, t.index_name, t.seq_in_index,
       CASE WHEN t.index_name='PRIMARY' THEN 'primary' WHEN t.non_unique=0 THEN 'unique' ELSE 'index' END,
       t.column_name, t.expression, CASE t.collation WHEN 'D' THEN 'DESC' WHEN 'A' THEN 'ASC' ELSE '' END,
       t.sub_part, t.index_type, NULL, IF(t.is_visible='YES','','INVISIBLE'), t.index_comment
  FROM information_schema.statistics t
 WHERE t.table_schema=?`,
	"foreignKeys": `
SELECT t.table_name, t.constraint_name, t.ordinal_position, t.column_name,
       t.referenced_table_schema, t.referenced_table_name, t.referenced_column_name,
       r.update_rule, r.delete_rule, r.match_option, ''
  FROM information_schema.key_column_usage t
  LEFT JOIN information_schema.referential_constraints r
    ON r.constraint_schema=t.constraint_schema AND r.table_name=t.table_name AND r.constraint_name=t.constraint_name
 WHERE t.referenced_table_name IS NOT NULL AND t.table_schema=?`,
	"checks": `
SELECT t.table_name, t.constraint_name, c.check_clause, t.enforced
  FROM information_schema.table_constraints t
  LEFT JOIN information_schema.check_constraints c
    ON c.constraint_schema=t.constraint_schema AND c.constraint_name=t.constraint_name
 WHERE t.constraint_type='CHECK' AND t.table_schema=?`,
}

var schemaPostgres = map[string]string{
	"tables": `
SELECT t.relname, CASE WHEN t.relkind IN ('r','p') THEN 'table' ELSE t.relkind::text END,
       am.amname, NULL, pg_catalog.obj_description(t.oid,'pg_class'),
       pg_catalog.concat_ws(' ',
          CASE WHEN t.relkind='p' THEN 'PARTITION BY '||pg_catalog.pg_get_partkeydef(t.oid) END,
          CASE WHEN t.relispartition THEN 'PARTITION '||pg_catalog.pg_get_expr(t.relpartbound,t.oid) END,
          CASE WHEN EXISTS(SELECT 1 FROM pg_catalog.pg_inherits h WHERE h.inhrelid=t.oid) THEN 'INHERITS' END,
          CASE WHEN t.relpersistence='u' THEN 'UNLOGGED' WHEN t.relpersistence='t' THEN 'TEMPORARY' END,
          CASE WHEN t.relrowsecurity THEN 'RLS' END, CASE WHEN t.relforcerowsecurity THEN 'FORCE RLS' END,
          pg_catalog.array_to_string(t.reloptions,','))
  FROM pg_catalog.pg_class t
  JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
  LEFT JOIN pg_catalog.pg_am am ON am.oid=t.relam
 WHERE t.relkind IN ('r','p','v','m','f','S') AND n.nspname=?`,
	"columns": `
SELECT t.relname, a.attname, row_number() OVER (PARTITION BY t.oid ORDER BY a.attnum),
       pg_catalog.format_type(a.atttypid,a.atttypmod), CASE WHEN a.attnotnull THEN 'NO' ELSE 'YES' END,
       CASE WHEN COALESCE(pg_catalog.to_jsonb(a)->>'attgenerated','')='' THEN pg_catalog.pg_get_expr(d.adbin,d.adrelid) END,
       CASE WHEN a.attidentity='a' THEN 'GENERATED ALWAYS AS IDENTITY'
            WHEN a.attidentity='d' THEN 'GENERATED BY DEFAULT AS IDENTITY'
            WHEN pg_catalog.to_jsonb(a)->>'attgenerated'='s' THEN 'GENERATED STORED'
            WHEN pg_catalog.to_jsonb(a)->>'attgenerated'='v' THEN 'GENERATED VIRTUAL' ELSE '' END,
       CASE WHEN COALESCE(pg_catalog.to_jsonb(a)->>'attgenerated','')<>'' THEN pg_catalog.pg_get_expr(d.adbin,d.adrelid) END,
       CASE WHEN co.oid IS NOT NULL THEN pg_catalog.format('%I.%I',ns.nspname,co.collname) END,
       pg_catalog.col_description(t.oid,a.attnum), NULL, tn.nspname
  FROM pg_catalog.pg_class t
  JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
  JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum>0 AND NOT a.attisdropped
  JOIN pg_catalog.pg_type ty ON ty.oid=a.atttypid
  JOIN pg_catalog.pg_namespace tn ON tn.oid=ty.typnamespace
  LEFT JOIN pg_catalog.pg_collation co ON co.oid=a.attcollation AND a.attcollation<>ty.typcollation
  LEFT JOIN pg_catalog.pg_namespace ns ON ns.oid=co.collnamespace
  LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid=t.oid AND d.adnum=a.attnum
 WHERE t.relkind IN ('r','p') AND n.nspname=?`,
	"indexes": `
SELECT t.relname, idx.relname, k.pos,
       CASE WHEN i.indisprimary THEN 'primary' WHEN c.contype='u' THEN 'unique'
            WHEN c.contype='x' THEN 'exclude' WHEN i.indisunique THEN 'uniqueIndex' ELSE 'index' END,
       a.attname, CASE WHEN a.attname IS NULL THEN pg_catalog.pg_get_indexdef(i.indexrelid,k.pos,false) END,
       CASE WHEN k.pos>i.indnkeyatts THEN 'INCLUDE'
            WHEN am.amname<>'btree' THEN ''
            WHEN i.indoption[k.pos-1]=3 THEN 'DESC'
            WHEN i.indoption[k.pos-1]=2 THEN 'ASC NULLS FIRST'
            WHEN i.indoption[k.pos-1]=1 THEN 'DESC NULLS LAST' ELSE 'ASC' END,
       NULL, am.amname, pg_catalog.pg_get_expr(i.indpred,i.indrelid),
       pg_catalog.concat_ws(' ',
          CASE WHEN NOT i.indisvalid OR NOT i.indisready OR NOT i.indislive THEN 'INVALID' END,
          CASE WHEN i.indisreplident THEN 'REPLICA IDENTITY' END,
          CASE WHEN i.indisclustered THEN 'CLUSTER' END,
          CASE WHEN (pg_catalog.to_jsonb(i)->>'indnullsnotdistinct')='true' THEN 'NULLS NOT DISTINCT' END,
          CASE WHEN c.condeferrable THEN 'DEFERRABLE' END, CASE WHEN c.condeferred THEN 'INITIALLY DEFERRED' END,
          CASE WHEN c.contype='x' THEN pg_catalog.pg_get_constraintdef(c.oid,false) END,
          CASE WHEN NOT op.opcdefault THEN pg_catalog.format('%I.%I',onn.nspname,op.opcname) END,
          CASE WHEN co.oid IS NOT NULL AND i.indcollation[k.pos-1]<>a.attcollation THEN pg_catalog.format('%I.%I',cn.nspname,co.collname) END,
          pg_catalog.array_to_string(idx.reloptions,',')),
       pg_catalog.obj_description(idx.oid,'pg_class')
  FROM pg_catalog.pg_class t
  JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
  JOIN pg_catalog.pg_index i ON i.indrelid=t.oid
  JOIN pg_catalog.pg_class idx ON idx.oid=i.indexrelid
  JOIN pg_catalog.pg_am am ON am.oid=idx.relam
  CROSS JOIN LATERAL pg_catalog.generate_series(1,i.indnatts) k(pos)
  LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum=i.indkey[k.pos-1]
  LEFT JOIN pg_catalog.pg_constraint c ON c.conindid=i.indexrelid AND c.conrelid=t.oid AND c.contype IN ('p','u','x')
  LEFT JOIN pg_catalog.pg_opclass op ON op.oid=i.indclass[k.pos-1]
  LEFT JOIN pg_catalog.pg_namespace onn ON onn.oid=op.opcnamespace
  LEFT JOIN pg_catalog.pg_collation co ON co.oid=i.indcollation[k.pos-1]
  LEFT JOIN pg_catalog.pg_namespace cn ON cn.oid=co.collnamespace
 WHERE n.nspname=?`,
	"foreignKeys": `
SELECT t.relname, c.conname, k.pos, a.attname, ns.nspname, r.relname, b.attname,
       CASE c.confupdtype WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT' WHEN 'c' THEN 'CASCADE'
            WHEN 'n' THEN 'SET NULL' WHEN 'd' THEN 'SET DEFAULT' END,
       CASE c.confdeltype WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT' WHEN 'c' THEN 'CASCADE'
            WHEN 'n' THEN 'SET NULL' WHEN 'd' THEN 'SET DEFAULT' END,
       CASE c.confmatchtype WHEN 's' THEN 'SIMPLE' WHEN 'f' THEN 'FULL' ELSE 'PARTIAL' END,
       pg_catalog.concat_ws(' ',CASE WHEN c.condeferrable THEN 'DEFERRABLE' END,
          CASE WHEN c.condeferred THEN 'INITIALLY DEFERRED' END, CASE WHEN NOT c.convalidated THEN 'NOT VALID' END,
          pg_catalog.to_jsonb(c)->>'confdelsetcols')
  FROM pg_catalog.pg_class t
  JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
  JOIN pg_catalog.pg_constraint c ON c.conrelid=t.oid AND c.contype='f'
  JOIN pg_catalog.pg_class r ON r.oid=c.confrelid
  JOIN pg_catalog.pg_namespace ns ON ns.oid=r.relnamespace
  CROSS JOIN LATERAL pg_catalog.generate_subscripts(c.conkey,1) k(pos)
  JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum=c.conkey[k.pos]
  JOIN pg_catalog.pg_attribute b ON b.attrelid=r.oid AND b.attnum=c.confkey[k.pos]
 WHERE n.nspname=?`,
	"checks": `
SELECT t.relname, c.conname, pg_catalog.pg_get_constraintdef(c.oid,false),
       CASE WHEN c.convalidated THEN 'YES' ELSE 'NO' END
  FROM pg_catalog.pg_class t
  JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
  JOIN pg_catalog.pg_constraint c ON c.conrelid=t.oid AND c.contype='c'
 WHERE n.nspname=?`,
}
