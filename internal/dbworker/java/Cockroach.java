import java.sql.*;
import java.util.*;

// pgJDBC catalog lookups use PostgreSQL-specific operators not supported
// by CockroachDB. Treat the native SHOW output as the source of truth.
final class Cockroach {
    static Reply definition(Metadata m, boolean view) throws SQLException {
        Reply out = new Reply();
        out.ddl = m.scalar("SHOW CREATE " + (view ? "VIEW " : "TABLE ") + m.db.qualified(m.req),2);
        if (out.ddl == null || out.ddl.isBlank()) throw new SQLException("未返回建表语句");
        if (Wire.jsonBytes(out.ddl) > Wire.JSON_BUDGET) throw new SQLException("DDL 超出传输限制");
        out.nativeDDL = true;
        return out;
    }

    static void columns(Metadata m) throws SQLException {
        String table = m.db.qualified(m.req);
        Map<String,Column> columns = new LinkedHashMap<>();
        // Obtain JDBC types for the visible fields without transferring data.
        // In particular, Cockroach INT8 is an eight-byte integer, not TINYINT.
        try (Statement stmt = m.db.conn.createStatement()) {
            m.op.watch(stmt);
            try (ResultSet rs = stmt.executeQuery("SELECT * FROM " + table + " LIMIT 0")) {
                ResultSetMetaData fields = rs.getMetaData();
                if (fields.getColumnCount() > Wire.MAX_COLUMNS) throw new SQLException("表字段数量超过上限");
                for (int i=1; i<=fields.getColumnCount(); i++) {
                    Column c = new Column();
                    c.name = fields.getColumnName(i);
                    c.jdbcType = fields.getColumnType(i);
                    c.type = fields.getColumnTypeName(i);
                    c.size = fields.getPrecision(i);
                    if (c.supportsScale() && c.size > 0) c.scale = fields.getScale(i);
                    columns.put(c.name,c);
                }
            }
        }
        m.select("SHOW COLUMNS FROM " + table + " WITH COMMENT",rs -> {
            if (rs.getBoolean("is_hidden")) return true;
            Column c = columns.get(rs.getString("column_name"));
            if (c == null) throw new SQLException("字段定义已变化，请重试");
            c.type = rs.getString("data_type");
            c.nullable = rs.getBoolean("is_nullable");
            c.defaultValue = rs.getString("column_default");
            c.comment = rs.getString("comment");
            String expr = rs.getString("generation_expression");
            c.generated = expr != null && !expr.isBlank();
            c.autoIncrement = c.defaultValue != null && c.defaultValue.startsWith("nextval(");
            m.addColumn(c);
            return true;
        });
        if (columns.size() != m.out.columns.size()) throw new SQLException("表字段信息不完整，请重试");
        if (m.req.objectType.toUpperCase(Locale.ROOT).contains("VIEW")) return;
        Map<String,DbIndex> indexes = new LinkedHashMap<>();
        String primary = m.scalar("SELECT constraint_name FROM [SHOW CONSTRAINTS FROM " + table
                                  + "] WHERE constraint_type='PRIMARY KEY'",1);
        // Storing and implicit fields include hidden row identifiers. Only
        // complete, visible key sets can be used for grid mutations.
        Set<String> invalid = new HashSet<>();
        m.select("SELECT index_name, non_unique, column_name FROM [SHOW INDEXES FROM " + table
                 + "] WHERE NOT storing AND NOT implicit ORDER BY index_name, seq_in_index",rs -> {
            String index = rs.getString(1), column = rs.getString(3);
            if (!columns.containsKey(column)) invalid.add(index);
            else m.addIndex(indexes,index,!rs.getBoolean(2),column);
            return true;
        });
        for (DbIndex idx : indexes.values()) {
            if (invalid.contains(idx.name())) continue;
            if (idx.name().equals(primary)) {
                int position = 0;
                for (String key : idx.columns()) {
                    Column c = columns.get(key);
                    c.primaryKey = true;
                    c.keyPosition = ++position;
                }
            }
            m.out.indexes.add(idx);
        }
    }
}
