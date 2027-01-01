import java.sql.*;
import java.util.*;

// EXECUTE grants may expose INFORMATION_SCHEMA rows without permission
// to read SHOW CREATE. Report the visible metadata, never invent a body.
final class MySqlRoutines {
    // Loadable functions are server objects, separate from stored routines.
    // Never retrieve UDF_LIBRARY / dl or ask the server to load any code.
    enum Source {
        PERFORMANCE("SELECT UDF_NAME,UDF_RETURN_TYPE,UDF_TYPE FROM performance_schema.user_defined_functions","UDF_NAME"),
        LEGACY("SELECT name,ret,type FROM mysql.func","name");

        final String sql, key;
        Source(String sql, String key) { this.sql = sql; this.key = key; }

        String description(ResultSet row) throws SQLException {
            String result = Objects.toString(row.getString(2),"");
            if (this == LEGACY) result = switch (result) {
                case "0" -> "STRING";
                case "1" -> "REAL";
                case "2" -> "INTEGER";
                case "4" -> "DECIMAL";
                default -> result;
            };
            return Objects.toString(row.getString(3),"") + " → " + result;
        }
    }

    static Source detect(DbSession db) {
        Source preferred = db.engine.equals("mysql") ? Source.PERFORMANCE : Source.LEGACY;
        try (Statement stmt = db.conn.createStatement()) {
            try (ResultSet rows = stmt.executeQuery(preferred.sql+" WHERE 1=0")) {
                return rows == null ? null : preferred;
            } catch (SQLException e) {
                // Fall back only for older MySQL layouts, never on access
                // denial, cancellation or an unavailable connection.
                if (preferred != Source.PERFORMANCE || (e.getErrorCode()!=1146 && e.getErrorCode()!=1054)) return null;
                try (ResultSet rows = stmt.executeQuery(Source.LEGACY.sql+" WHERE 1=0")) {
                    return rows == null ? null : Source.LEGACY;
                }
            }
        } catch (SQLException | UnsupportedOperationException unavailable) { return null; }
    }

    static void globals(Metadata m) throws SQLException {
        Source source = m.db.mysqlFunctions;
        if (source == null) throw ObjectCatalog.unsupported();
        m.select(source.sql+" ORDER BY "+source.key,
            row -> m.add("","",row.getString(1),"GLOBAL FUNCTION",source.description(row)));
    }

    static Reply globalDetails(Metadata m) throws SQLException {
        Source source = m.db.mysqlFunctions;
        if (source == null) throw ObjectCatalog.unsupported();
        String[] result = {null};
        m.select(source.sql+" WHERE "+source.key+"=?",row -> {
            if (!m.req.table.equals(row.getString(1))) return true;
            result[0] = "可加载函数  " + m.req.table + "\n" + source.description(row);
            return false;
        },m.req.table);
        return RoutineDetails.reply(result[0]);
    }

    // SHOW CREATE addresses triggers by name alone. A stale tree entry
    // must not return the definition of a replacement on another table.
    static void checkIdentity(Metadata m) throws SQLException {
        Request r = m.req;
        if (r.objectType.equals("TRIGGER") && !r.ownerTable.isEmpty()) {
            String owner = m.scalar("SELECT event_object_table FROM information_schema.triggers " +
                "WHERE trigger_schema=? AND trigger_name=?",1,m.catalog,r.table);
            if (!r.ownerTable.equals(owner)) throw new SQLException("无法确认触发器所属表，请刷新列表并检查查看权限");
        } else if ((r.objectType.equals("FUNCTION") || r.objectType.equals("PROCEDURE")) &&
                !r.specificName.isEmpty() && !r.specificName.equals(r.table)) {
            String specific = m.scalar("SELECT specific_name FROM information_schema.routines " +
                "WHERE routine_schema=? AND routine_type=? AND routine_name=?",1,m.catalog,r.objectType,r.table);
            if (!r.specificName.equals(specific)) throw new SQLException("无法确认例程标识，请刷新列表并检查查看权限");
        }
    }

    static String details(Metadata m) throws SQLException {
        Request r = m.req;
        if (m.catalog.isEmpty()) return null;
        StringJoiner lines = new StringJoiner("\n");
        if (r.objectType.equals("TRIGGER")) {
            m.select("SELECT event_object_table,action_timing,event_manipulation,action_statement " +
                "FROM information_schema.triggers WHERE trigger_schema=? AND trigger_name=?", row -> {
                if (!r.ownerTable.isEmpty() && !r.ownerTable.equals(row.getString(1))) return true;
                lines.add("所属表  " + row.getString(1))
                     .add("触发条件  " + row.getString(2) + " " + row.getString(3));
                append(lines,"触发语句",row.getString(4));
                return false;
            },m.catalog,r.table);
        } else if (r.objectType.equals("FUNCTION") || r.objectType.equals("PROCEDURE")) {
            m.select("SELECT specific_name,dtd_identifier,is_deterministic,sql_data_access,routine_comment,routine_definition " +
                "FROM information_schema.routines WHERE routine_schema=? AND routine_type=? AND routine_name=?", row -> {
                if (!r.specificName.isEmpty() && !r.specificName.equals(row.getString(1))) return true;
                lines.add("名称  " + r.table);
                if (r.objectType.equals("FUNCTION")) append(lines,"返回类型",row.getString(2));
                append(lines,"确定性",row.getString(3));
                append(lines,"数据访问",row.getString(4));
                append(lines,"注释",row.getString(5));
                append(lines,"例程体",row.getString(6));
                return false;
            },m.catalog,r.objectType,r.table);
        }
        if (lines.length() == 0) return null;
        return lines.add("服务端未提供完整创建语句，请检查查看权限。").toString();
    }

    private static void append(StringJoiner lines, String label, String value) {
        if (value != null && !value.isBlank()) lines.add(label + "  " + value);
    }
}
