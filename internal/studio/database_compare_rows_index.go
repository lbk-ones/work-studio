package studio

import (
	"fmt"

	p "work-studio/pkg/agentprotocol"
)

// JDBC's getIndexInfo can omit expression keys and partial-index predicates.
// Also verify PostgreSQL key scope for parents with inherited rows.
// Reject truncated catalog reads instead of checking an incomplete prefix.
func (c *compareCursor) verifyUnique() (bool, error) {
	namespace := c.table.Schema
	query := `
SELECT i.relname, a.attname
FROM pg_catalog.pg_index x
JOIN pg_catalog.pg_class i ON x.indexrelid = i.oid
JOIN pg_catalog.pg_class t ON x.indrelid = t.oid
JOIN pg_catalog.pg_namespace n ON t.relnamespace = n.oid
CROSS JOIN LATERAL pg_catalog.unnest(x.indkey) WITH ORDINALITY k(attnum,pos)
JOIN pg_catalog.pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum
WHERE n.nspname = ? AND t.relname = ?
  AND k.pos <= COALESCE((pg_catalog.to_jsonb(x)->>'indnkeyatts')::integer, x.indnatts)
  AND (t.relkind='p' OR t.relkind='r' AND NOT EXISTS (
       SELECT 1 FROM pg_catalog.pg_inherits child WHERE child.inhparent=t.oid))
  AND x.indisunique AND x.indisvalid AND x.indisready
  AND x.indpred IS NULL AND x.indexprs IS NULL LIMIT 1001`
	if c.plan.engine == "mysql" {
		namespace = c.table.Catalog
		query = `
SELECT INDEX_NAME, COLUMN_NAME
FROM information_schema.STATISTICS
WHERE CAST(TABLE_SCHEMA AS BINARY) = CAST(? AS BINARY)
  AND CAST(TABLE_NAME AS BINARY) = CAST(? AS BINARY) AND NON_UNIQUE = 0 LIMIT 1001`
	}
	res, err := c.run(p.DBRequest{Action: "query", SQL: query, Params: []*string{&namespace, &c.table.Table},
		ParamTypes: []string{"VARCHAR", "VARCHAR"}, Limit: 1000, Timeout: 30})
	if err != nil {
		return false, fmt.Errorf("复核目标唯一索引失败：%w", err)
	}
	if res.More || res.Cursor != "" || len(res.Rows) > 1000 {
		return false, nil
	}
	byName := map[string]int{}
	var indexes []p.DBIndex
	for _, row := range res.Rows {
		if len(row) != 2 || row[0] == nil {
			return false, nil
		}
		name := *row[0]
		pos, ok := byName[name]
		if !ok {
			pos = len(indexes)
			byName[name] = pos
			indexes = append(indexes, p.DBIndex{Name: name, Unique: true})
		}
		if row[1] == nil {
			// MySQL reports a NULL column name for a functional key part.
			indexes[pos].Unique = false
		} else {
			indexes[pos].Columns = append(indexes[pos].Columns, *row[1])
		}
	}
	return c.plan.coversUnique(indexes), nil
}
