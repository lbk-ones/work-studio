import java.sql.*;

// Explicit field-lineage requests only. Do not make SHOW CREATE VIEW or
// describe(view) more expensive, or issue a probe while opening a workspace.
final class MySQLViewSources {
    static Reply read(Metadata m) throws SQLException {
        Request q = m.req;
        if (!m.db.engine.equals("mysql") || !q.objectType.equals("VIEW") || q.catalog.isEmpty() ||
                q.table.isEmpty() || !q.schema.isEmpty() || !q.sql.isEmpty() || q.params.length != 0)
            throw new SQLException("不支持此视图依赖请求");
        m.select("""
            SELECT u.VIEW_SCHEMA,u.VIEW_NAME,u.TABLE_SCHEMA,u.TABLE_NAME,
                   t.TABLE_SCHEMA,t.TABLE_NAME,t.TABLE_TYPE
              FROM information_schema.VIEW_TABLE_USAGE u
              LEFT JOIN information_schema.TABLES t
                ON t.TABLE_SCHEMA=u.TABLE_SCHEMA AND t.TABLE_NAME=u.TABLE_NAME
             WHERE u.VIEW_SCHEMA=? AND u.VIEW_NAME=?
             ORDER BY u.TABLE_SCHEMA,u.TABLE_NAME LIMIT 257
            """, row -> {
            String catalog = row.getString(3), table = row.getString(4), type = row.getString(7);
            // A connection collation can match a namesake with different
            // casing. Never use such a row to disambiguate a bare identifier.
            if (!q.catalog.equals(row.getString(1)) || !q.table.equals(row.getString(2)) ||
                    catalog == null || !catalog.equals(row.getString(5)) ||
                    table == null || !table.equals(row.getString(6)) ||
                    !("BASE TABLE".equals(type) || "VIEW".equals(type)) ||
                    m.out.dependencies.size() >= 256 ||
                    !m.addDependency(new DbObject(catalog,"",table,type,""))) {
                m.out.truncated = true;
                m.out.message = "视图依赖不完整或路径不唯一，未绑定省略路径的字段";
                return false;
            }
            return true;
        },q.catalog,q.table);
        return m.out;
    }
}
