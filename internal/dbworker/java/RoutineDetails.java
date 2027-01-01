import java.sql.*;
import java.util.*;

// A parameter list, a Java class or a function body alone is not a replayable
// statement. Return such details as plain text without setting ddl/nativeDDL.
final class RoutineDetails {
    static Reply reply(String text) throws SQLException {
        if (text == null || text.isBlank())
            throw new SQLException("没有可用的对象详情，请检查对象名称、所属范围及查看权限");
        if (Wire.jsonBytes(text) > Wire.JSON_BUDGET) throw new SQLException("对象详情超出传输限制");
        Reply out = new Reply();
        out.message = text.strip();
        return out;
    }

    static boolean isRoutine(String kind) {
        return switch (kind) {
            case "FUNCTION","GLOBAL FUNCTION","PROCEDURE","TRIGGER","EVENT TRIGGER","DATABASE TRIGGER","SERVER TRIGGER" -> true;
            default -> false;
        };
    }

    static boolean canFallback(Metadata m, SQLException failure) {
        String state = Objects.toString(failure.getSQLState(),"");
        return !m.db.transaction && isRoutine(m.req.objectType)
            && !(failure instanceof SQLTimeoutException || failure instanceof SQLRecoverableException)
            && !state.startsWith("08") && !state.equals("57014");
    }

    static String describe(Metadata m) throws SQLException {
        return switch (m.db.engine) {
            case "generic" -> jdbc(m);
            case "mysql","mariadb","oceanbase" -> MySqlRoutines.details(m);
            case "h2" -> h2(m);
            case "hive" -> hive(m);
            case "iotdb","tdengine" -> timeSeries(m);
            case "clickhouse" -> m.scalar("SELECT concat('函数来源  ',toString(origin)) FROM system.functions "+
                "WHERE name=? AND origin!='System'",1,m.req.table);
            case "oracle","dm","yashandb","postgresql","opengauss","gaussdb","vastbase","kingbase",
                 "sqlserver","db2","iris","gbase","shenzhou" -> VendorRoutines.details(m);
            default -> null;
        };
    }

    // getFunctionColumns and getProcedureColumns use patterns rather than
    // exact identifiers. Recheck returned rows, including the specific name.
    static String jdbc(Metadata m) throws SQLException {
        Request r = m.req;
        boolean fn = r.objectType.equals("FUNCTION");
        if (!fn && !r.objectType.equals("PROCEDURE")) return null;
        DatabaseMetaData md = m.db.conn.getMetaData();
        String catalog = m.jdbcCatalog(), schema = m.pattern(m.schema), name = m.pattern(r.table);
        StringBuilder text = new StringBuilder();
        String overload = null;
        try (ResultSet rows = fn ? md.getFunctionColumns(catalog,schema,name,"%")
                                 : md.getProcedureColumns(catalog,schema,name,"%")) {
            while (rows != null && rows.next()) {
                m.op.check();
                if (!r.table.equals(rows.getString(3)) || !ObjectCatalog.matchesRoutineScope(rows,catalog,m.schema)) continue;
                String id = DbSession.optional(() -> rows.getString("SPECIFIC_NAME"),"");
                if (!r.specificName.isEmpty() && !id.equals(r.specificName)) continue;
                if (overload != null && !id.equals(overload)) throw new SQLException("存在多个同名对象，请选择具体重载后重试");
                overload = id;
                int mode = rows.getInt(5);
                String label = switch (mode) {
                    case 1 -> "IN";
                    case 2 -> "INOUT";
                    case 3 -> fn ? "OUT" : "结果列";
                    case 4 -> fn ? "返回值" : "OUT";
                    case 5 -> fn ? "结果列" : "返回值";
                    default -> "参数";
                };
                line(text,label+"  "+Objects.toString(rows.getString(4),"")+"  "+Objects.toString(rows.getString(7),""));
            }
        } catch (SQLFeatureNotSupportedException | UnsupportedOperationException | AbstractMethodError unavailable) {
            text.setLength(0);
        }
        if (!text.isEmpty()) return text.toString();

        // A void procedure without parameters has no column rows. Verify the
        // exact routine still exists before displaying its catalog metadata.
        m.op.check();
        String info = null;
        try (ResultSet rows = ObjectCatalog.routines(md,r.objectType,catalog,schema,name)) {
            while (rows != null && rows.next()) {
                m.op.check();
                if (!r.table.equals(rows.getString(3)) || !ObjectCatalog.matchesRoutineScope(rows,catalog,m.schema)) continue;
                String id = DbSession.optional(() -> rows.getString("SPECIFIC_NAME"),"");
                if (!r.specificName.isEmpty() && !r.specificName.equals(id)) continue;
                if (info != null) throw new SQLException("存在多个同名对象，请选择具体重载后重试");
                info = (fn ? "函数  " : "存储过程  ")+r.table+"\n驱动未返回参数或返回值信息。";
            }
        }
        return info;
    }

    private static void line(StringBuilder text, String value) throws SQLException {
        if (value == null || value.isBlank()) return;
        if (text.length()+value.length() > Wire.JSON_BUDGET) throw new SQLException("对象详情超出传输限制");
        if (!text.isEmpty()) text.append('\n');
        text.append(value);
    }

    private static String h2(Metadata m) throws SQLException {
        CatalogDefinition.checkContext(m);
        Request r = m.req;
        StringBuilder text = new StringBuilder();
        if (r.objectType.equals("TRIGGER")) {
            m.select("""
                SELECT action_timing,event_manipulation,event_object_table,action_orientation,java_class
                  FROM information_schema.triggers
                 WHERE trigger_schema=? AND trigger_name=? AND (?='' OR event_object_table=?)
                 ORDER BY event_manipulation
                """, row -> {
                line(text,row.getString(1)+" "+row.getString(2)+" ON "+row.getString(3)+" FOR EACH "+row.getString(4));
                line(text,row.getString(5));
                return true;
            },m.schema,r.table,r.ownerTable,r.ownerTable);
        } else {
            String[] selected = new String[1];
            m.select("""
                SELECT specific_name,external_name,routine_definition,data_type
                  FROM information_schema.routines
                 WHERE routine_schema=? AND routine_name=? AND routine_type=? AND (?='' OR specific_name=?)
                """, row -> {
                if (!text.isEmpty()) throw new SQLException("存在多个同名对象，请选择具体重载后重试");
                selected[0] = row.getString(1);
                line(text,"签名  "+selected[0]);
                line(text,row.getString(2));
                if (row.getString(4) != null) line(text,"返回类型  "+row.getString(4));
                line(text,row.getString(3));
                return true;
            },m.schema,r.table,r.objectType,r.specificName,r.specificName);
            if (!text.isEmpty())
                m.select("SELECT parameter_mode,parameter_name,data_type FROM information_schema.parameters "+
                    "WHERE specific_schema=? AND specific_name=? ORDER BY ordinal_position", row -> {
                    line(text,row.getString(1)+"  "+row.getString(2)+"  "+row.getString(3));
                    return true;
                },m.schema,selected[0]);
        }
        return text.toString();
    }

    private static String hive(Metadata m) throws SQLException {
        String name = m.db.quote(m.req.table);
        // Qualified persistent functions and unqualified built-ins can coexist.
        if (!m.req.specificName.isEmpty()) {
            if (!(m.catalog+"."+m.req.table).equalsIgnoreCase(m.req.specificName)) throw new SQLException("函数所属数据库不匹配");
            name = m.db.quote(m.catalog)+"."+name;
        }
        StringBuilder text = new StringBuilder();
        m.select("DESCRIBE FUNCTION EXTENDED "+name, row -> {
            line(text,row.getString(1));
            return true;
        });
        return text.toString();
    }

    private static String timeSeries(Metadata m) throws SQLException {
        StringBuilder text = new StringBuilder();
        m.select(TimeSeries.functionDetailsSQL(m), row -> {
            if (!m.req.table.equals(row.getString(1))) return true;
            ResultSetMetaData md = row.getMetaData();
            for (int i=2; i<=md.getColumnCount(); i++) {
                String value = row.getString(i);
                if (value != null && !value.isBlank()) line(text,md.getColumnLabel(i)+"  "+value);
            }
            return false;
        });
        return text.toString();
    }

    static Reply trino(Metadata m) throws SQLException {
        if (m.catalog.isEmpty() || m.schema.isEmpty()) throw new SQLException("请先选择目录和模式");
        Request r = m.req;
        String scope = m.db.quote(m.catalog)+"."+m.db.quote(m.schema);
        String[] description = new String[1];
        String[] selected = new String[1];
        String filter = r.table.matches("[a-zA-Z_][a-zA-Z_0-9]*") ? " LIKE '"+r.table+"'" : "";
        m.select("SHOW FUNCTIONS FROM "+scope+filter, row -> {
            if (!r.table.equals(row.getString(1))) return true;
            String signature = "("+Objects.toString(row.getString(3),"")+")";
            if (!r.specificName.isEmpty() && !r.specificName.equals(signature)) return true;
            if (description[0] != null) throw new SQLException("存在多个同名对象，请选择具体重载后重试");
            selected[0] = signature.replace(", ",",");
            description[0] = r.table+signature+" → "+row.getString(2)+"\n"+row.getString(4)+"\n"+Objects.toString(row.getString(6),"");
            return true;
        });
        if (description[0] == null) throw new SQLException("找不到指定的函数或重载，请刷新对象列表");
        // SHOW CREATE FUNCTION returns the overloads in no particular order.
        // Never interpolate a signature supplied by the caller into SQL.
        List<String> matches = new ArrayList<>(2);
        try {
            m.select("SHOW CREATE FUNCTION "+scope+"."+m.db.quote(r.table), row -> {
                String ddl = row.getString(1);
                if (selected[0].equals(trinoSignature(ddl))) matches.add(ddl);
                return matches.size() < 2;
            });
        } catch (SQLException failure) {
            m.op.check();
            if (!canFallback(m,failure)) throw failure;
            return reply(description[0]);
        }
        if (matches.size() != 1) return reply(description[0]);
        Reply out = new Reply();
        out.ddl = matches.get(0).strip();
        if (Wire.jsonBytes(out.ddl) > Wire.JSON_BUDGET) throw new SQLException("DDL 超出传输限制");
        out.nativeDDL = true;
        return out;
    }

    // Trino formats each parameter as <name> <type>. Ignore commas inside
    // quoted names or nested types. Unknown formats retain read-only details.
    static String trinoSignature(String ddl) {
        String prefix = "CREATE FUNCTION ";
        if (ddl == null || !ddl.startsWith(prefix)) return null;
        StringJoiner types = new StringJoiner(",","(",")");
        int depth = 0, start = -1, type = -1;
        boolean quoted = false;
        for (int i=prefix.length(); i<ddl.length(); i++) {
            char c = ddl.charAt(i);
            if (c == '"') quoted = !quoted;
            if (quoted) continue;
            if (c == '(') {
                if (depth++ == 0) start = i+1;
            } else if (depth == 1 && (c == ',' || c == ')')) {
                if (type >= 0) {
                    String value = ddl.substring(type,i).strip();
                    if (value.isEmpty() || value.contains("\"")) return null;
                    types.add(value.replace(", ",","));
                } else if (c != ')' || types.length() != 2 || start != i) return null;
                if (c == ')') return types.toString();
                start = i+1;
                type = -1;
            } else if (c == ')') depth--;
            else if (depth == 1 && type < 0 && Character.isWhitespace(c)) {
                if (start == i) start++;
                else type = i+1;
            }
        }
        return null;
    }
}
