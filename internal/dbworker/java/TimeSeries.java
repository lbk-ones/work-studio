import java.sql.*;
import java.util.*;

// TDengine WebSocket and Apache IoTDB Table SQL both expose a database
// above the relation. Neither has a JDBC schema below it.
final class TimeSeries {
    private static boolean td(Metadata m) { return m.db.engine.equals("tdengine"); }

    // The two drivers support different subsets of PreparedStatement for
    // catalog queries. Only use standard string literals in generated SQL.
    private static String value(String s) throws SQLException {
        if (s.indexOf('\\') >= 0 || s.indexOf(0) >= 0 || s.indexOf('\'') >= 0 || s.length() > 512)
            throw new SQLException("时序库目录查询不支持当前名称或筛选内容");
        return "'" + s + "'";
    }

    static String functionDetailsSQL(Metadata m) throws SQLException {
        // TDengine SHOW FUNCTIONS only returns names. Avoid fetching the
        // potentially large binary func_body from the information schema.
        return td(m) ? "SELECT name,output_type,`aggregate`,func_language,create_time,`comment` " +
                "FROM information_schema.ins_functions WHERE name="+value(m.req.table)+" LIMIT 1"
                : "SHOW FUNCTIONS";
    }

    static void tables(Metadata m) throws SQLException {
        if (m.catalog.isEmpty()) throw new SQLException("请先选择数据库");
        boolean td = td(m);
        String database = value(m.catalog);
        String sql;
        if (td) {
            String tables = "SELECT table_name, stable_name, 0 AS special FROM information_schema.ins_tables WHERE db_name=" + database;
            String stables = "SELECT stable_name AS table_name, '' AS stable_name, 1 AS special FROM information_schema.ins_stables WHERE db_name=" + database;
            String source = switch (m.req.objectType) {
                case "TABLE" -> tables;
                case "SUPER TABLE" -> stables;
                default -> tables + " UNION ALL " + stables;
            };
            // Completion requests omit the relation kind. One ordered page
            // prevents skipping child tables when both kinds cross a boundary.
            sql = "SELECT table_name,stable_name,special FROM (" + source + ") AS ws_tables WHERE 1=1";
        } else sql = "SELECT table_name,comment FROM information_schema.tables WHERE database=" + database;
        if (!m.req.table.isEmpty()) sql += " AND lower(table_name)=" + value(m.req.table.toLowerCase(Locale.ROOT));
        if (!m.req.search.isEmpty()) {
            String text = value(m.req.search);
            sql += td ? " AND position(" + text + " IN lower(table_name))>0"
                      : " AND strpos(lower(table_name)," + text + ")>0";
        }
        sql += " ORDER BY table_name LIMIT " + (m.req.limit + 1) + " OFFSET " + m.req.offset;
        m.select(sql,row -> {
            String name = row.getString(1), extra = Objects.toString(row.getString(2),"");
            if (td && !extra.isEmpty()) extra = "超级表 " + extra;
            boolean stable = td && row.getInt(3) == 1;
            return m.addPageItem(new DbObject(m.catalog,"",name,stable ? "SUPER TABLE" : "TABLE",extra));
        });
    }

    static void columns(Metadata m) throws SQLException {
        boolean td = td(m);
        m.select("DESCRIBE " + m.db.qualified(m.req), rs -> {
            Column c = new Column();
            c.name = rs.getString(1);
            c.type = rs.getString(2);
            String kind = Objects.toString(rs.getString(td ? 4 : 3),"");
            if (td && m.out.columns.isEmpty() && "TIMESTAMP".equals(c.type)) kind = "TIME";
            c.comment = kind;
            c.nullable = !kind.equals("TIME");
            Metadata.readType(c);
            c.jdbcType = switch (c.type.toUpperCase(Locale.ROOT)) {
                case "BINARY","STRING","TEXT" -> Types.VARCHAR;
                case "BOOL" -> Types.BOOLEAN;
                case "NCHAR" -> Types.NVARCHAR;
                case "INT32" -> Types.INTEGER;
                case "INT64" -> Types.BIGINT;
                default -> c.jdbcType;
            };
            if (td) c.size = rs.getInt(3);
            // A time value need not identify a unique device. There is no
            // reliable row key for a general-purpose data-grid mutation.
            m.addColumn(c);
            return true;
        });
    }

    static Reply definition(Metadata m) throws SQLException {
        Reply out = new Reply();
        out.ddl = m.scalar("SHOW CREATE TABLE " + m.db.qualified(m.req),2);
        if (out.ddl == null || out.ddl.isBlank()) throw new SQLException("当前对象没有可用的建表语句");
        if (Wire.jsonBytes(out.ddl) > Wire.JSON_BUDGET) throw new SQLException("DDL 超出传输限制");
        out.nativeDDL = true;
        return out;
    }
}
