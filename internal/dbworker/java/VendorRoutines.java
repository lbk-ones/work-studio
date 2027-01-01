import java.sql.*;
import java.util.*;

// Preserve the identity from the selected row. A source fragment or catalog
// description is returned only as text, never as an executable definition.
final class VendorRoutines {
    private VendorRoutines() {}

    enum PgSource {
        LEGACY, TEXT, RECORD;

        static PgSource detect(Set<String> readable) {
            if (!readable.contains("prokind") || !readable.contains("pg_get_function_identity_arguments:text")
                    || !readable.contains("pg_get_function_result:text")) return LEGACY;
            if (readable.contains("pg_get_functiondef:text")) return TEXT;
            if (readable.contains("proisagg") && readable.contains("pg_get_functiondef:record")) return RECORD;
            return LEGACY;
        }
    }

    static boolean pgCatalog(Metadata m) {
        // prokind was introduced with procedures in PostgreSQL 11. Forks
        // with a different version scheme advertise the actual catalog API.
        return m.db.engine.equals("postgresql")
            ? m.db.objectKinds.contains("PROCEDURE")
            : m.db.pgRoutineSource != PgSource.LEGACY;
    }

    // Both Gauss variants mark procedures as FUNCTION in information_schema.
    // The native OID also avoids truncating the suffix of long overload names
    // to information_schema.sql_identifier's length on PostgreSQL.
    private static String pgFrom(Metadata m) {
        String type = m.req.objectType.equals("PROCEDURE") ? "p.prokind='p'" : "p.prokind<>'p'";
        return " FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace "+
            "WHERE n.nspname=? AND "+type+" AND (pg_catalog.pg_has_role(p.proowner,'USAGE') "+
            "OR pg_catalog.has_function_privilege(p.oid,'EXECUTE'))";
    }

    static void pgList(Metadata m) throws SQLException {
        Request r = m.req;
        String sql = "SELECT p.proname,p.oid,pg_catalog.pg_get_function_identity_arguments(p.oid)"+
            pgFrom(m)+(r.search.isEmpty() ? "" : " AND pg_catalog.strpos(pg_catalog.lower(p.proname),?)>0")+
            " ORDER BY p.proname,p.oid LIMIT ?::int OFFSET ?::int";
        String count = Integer.toString(r.limit+1), start = Integer.toString(r.offset);
        m.select(sql,row -> {
            String name = row.getString(1), signature = Objects.toString(row.getString(3),"");
            return m.addPageItem(new DbObject(m.catalog,m.schema,name,r.objectType,
                "("+signature+")","",name+"_"+row.getString(2)));
        },r.search.isEmpty() ? new String[]{m.schema,count,start} : new String[]{m.schema,r.search,count,start});
    }

    static String pgLoad(Metadata m, boolean ddl) throws SQLException {
        Request r = m.req;
        // Two matches suffice to reject an ambiguous legacy request without
        // buffering every overload's DDL in an auto-commit JDBC result.
        if (!pgCatalog(m)) {
            // Older PostgreSQL releases also list aggregates as functions.
            // Avoid calling pg_get_functiondef on them inside a transaction.
            String definition = "pg_catalog.pg_get_functiondef(p.oid)";
            if (m.db.engine.equals("postgresql") && !m.db.cockroach)
                definition = "CASE WHEN NOT EXISTS (SELECT 1 FROM pg_catalog.pg_aggregate a "+
                    "WHERE a.aggfnoid=p.oid) THEN "+definition+" END";
            String result = one(m,"SELECT "+definition+" FROM pg_catalog.pg_proc p "+
                "JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace "+
                "JOIN information_schema.routines r ON r.routine_schema=n.nspname AND r.routine_name=p.proname "+
                "AND r.specific_name=p.proname||'_'||p.oid::text "+
                "WHERE n.nspname=? AND p.proname=? AND r.routine_type=?"+
                (r.specificName.isEmpty() ? "" : " AND r.specific_name=?")+" LIMIT 2",new String[0],
                r.specificName.isEmpty() ? new String[]{m.schema,r.table,r.objectType}
                    : new String[]{m.schema,r.table,r.objectType,r.specificName});
            return pgDefinition(m,result);
        }
        // pg_get_functiondef returns (headerlines,definition) on Gauss. In
        // PostgreSQL an aggregate would throw and abort a user transaction.
        String select = m.db.pgRoutineSource == PgSource.RECORD
            ? "CASE WHEN NOT p.proisagg THEN (pg_catalog.pg_get_functiondef(p.oid)).definition END"
            : "CASE WHEN p.prokind<>'a' THEN pg_catalog.pg_get_functiondef(p.oid) END";
        if (!ddl) select = "pg_catalog.pg_get_function_identity_arguments(p.oid),pg_catalog.pg_get_function_result(p.oid)";
        String sql = "SELECT "+select+pgFrom(m)+" AND p.proname=?";
        if (!r.specificName.isEmpty()) sql += " AND p.proname||'_'||p.oid::text=?";
        String result = one(m,sql+" LIMIT 2",ddl ? new String[0] : new String[]{"参数","返回类型"},r.specificName.isEmpty()
            ? new String[]{m.schema,r.table} : new String[]{m.schema,r.table,r.specificName});
        return ddl ? pgDefinition(m,result) : result;
    }

    private static String pgDefinition(Metadata m, String result) {
        // CockroachDB returns a bare name for pg_catalog built-ins.
        if (m.db.cockroach && result != null && !result.stripLeading().regionMatches(true,0,"CREATE ",0,7))
            return null;
        return result;
    }

    static String sqlServerTypes(String kind) throws SQLException {
        return switch (kind) {
            case "FUNCTION" -> "'FN','IF','TF','FS','FT','AF'";
            case "PROCEDURE" -> "'P','PC'";
            case "TRIGGER" -> "'TR','TA'";
            default -> throw ObjectCatalog.unsupported();
        };
    }

    static String sqlServer(Metadata m, boolean ddl) throws SQLException {
        Request r = m.req;
        boolean server = r.objectType.equals("SERVER TRIGGER");
        String sys = server || m.catalog.isEmpty() ? "sys." : m.db.quote(m.catalog)+".sys.";
        if (server || r.objectType.equals("DATABASE TRIGGER")) {
            if (!r.ownerTable.isEmpty()) return null;
            String src = server ? "sys.server_" : sys;
            return one(m,"SELECT "+(ddl ? "d.definition" : "o.type_desc,o.is_disabled,o.create_date,o.modify_date")+
                " FROM "+src+"triggers o "+
                (ddl ? "LEFT JOIN "+src+"sql_modules d ON d.object_id=o.object_id " : "")+
                "WHERE o.name=?"+(server ? "" : " AND o.parent_class=0"),
                ddl ? new String[0] : new String[]{"类型","已禁用","创建时间","修改时间"},r.table);
        }
        // CLR objects, encrypted modules and restricted users can lack a
        // sql_modules row or a visible definition. Keep the object metadata.
        return one(m,"SELECT "+(ddl ? "d.definition" : "o.type_desc,o.create_date,o.modify_date")+
            " FROM "+sys+"objects o JOIN "+sys+"schemas s ON s.schema_id=o.schema_id "+
            (ddl ? "LEFT JOIN "+sys+"sql_modules d ON d.object_id=o.object_id " : "")+
            "LEFT JOIN "+sys+"objects t ON t.object_id=o.parent_object_id AND t.schema_id=o.schema_id "+
            "WHERE s.name=? AND o.name=? AND o.type IN ("+sqlServerTypes(r.objectType)+") AND (?='' OR t.name=?)",
            ddl ? new String[0] : new String[]{"类型","创建时间","修改时间"},m.schema,r.table,r.ownerTable,r.ownerTable);
    }

    // Db2 infers CHAR(1) for a marker compared with ''. Binding an actual
    // overload identifier to that marker fails with SQLCODE -302.
    static String db2(Metadata m, boolean ddl) throws SQLException {
        Request r = m.req;
        if (r.objectType.equals("TRIGGER")) {
            return one(m,"SELECT "+(ddl ? "text" : "tabschema,tabname,trigtime,trigevent,valid")+
                " FROM syscat.triggers WHERE trigschema=? AND trigname=?"+
                (r.ownerTable.isEmpty() ? "" : " AND tabschema=trigschema AND tabname=?"),
                ddl ? new String[0] : new String[]{"所属模式","所属表","触发时机","事件","有效"},
                r.ownerTable.isEmpty() ? new String[]{m.schema,r.table} : new String[]{m.schema,r.table,r.ownerTable});
        }
        String type = r.objectType.substring(0,1);
        return one(m,"SELECT "+(ddl ? "text" : "language,parm_count,deterministic,valid")+
            " FROM syscat.routines WHERE routineschema=? AND routinename=? AND routinetype=?"+
            (r.specificName.isEmpty() ? "" : " AND specificname=?"),
            ddl ? new String[0] : new String[]{"语言","参数个数","确定性","有效"},r.specificName.isEmpty()
                ? new String[]{m.schema,r.table,type} : new String[]{m.schema,r.table,type,r.specificName});
    }

    static String details(Metadata m) throws SQLException {
        Request r = m.req;
        String kind = r.objectType;
        if (m.db.engine.equals("sqlserver")) return sqlServer(m,false);
        if (m.db.engine.equals("postgresql") && kind.equals("EVENT TRIGGER")) {
            if (!r.ownerTable.isEmpty() || !r.specificName.isEmpty()) return null;
            return one(m,"""
                SELECT e.evtevent,COALESCE(pg_catalog.array_to_string(e.evttags,', '),'全部'),
                       pg_catalog.format('%I.%I()',n.nspname,p.proname),pg_catalog.pg_get_userbyid(e.evtowner),
                       CASE e.evtenabled WHEN 'D' THEN '已禁用' WHEN 'A' THEN '始终启用'
                            WHEN 'R' THEN '仅副本启用' ELSE '已启用' END
                  FROM pg_catalog.pg_event_trigger e JOIN pg_catalog.pg_proc p ON p.oid=e.evtfoid
                  JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace WHERE e.evtname=?
                """,new String[]{"事件","命令标签","执行函数","所有者","状态"},r.table);
        }
        boolean trigger = kind.equals("TRIGGER");
        if (!trigger && !kind.equals("FUNCTION") && !kind.equals("PROCEDURE")) return null;
        if (m.db.engine.equals("gbase") || m.db.engine.equals("shenzhou")) {
            if (!trigger) return RoutineDetails.jdbc(m);
            if (m.db.engine.equals("gbase"))
                return one(m,"SELECT t.tabname,g.event FROM systriggers g JOIN systables t ON g.tabid=t.tabid "+
                    "WHERE g.owner=? AND g.trigname=? AND t.tabname=?",new String[]{"所属表","事件"},m.schema,r.table,r.ownerTable);
        }
        CatalogDefinition.checkContext(m);
        if (m.db.engine.equals("db2")) return db2(m,false);
        if (Set.of("oracle","dm","yashandb").contains(m.db.engine)) {
            if (trigger)
                return one(m,"SELECT table_owner,table_name,trigger_type,triggering_event,status,trigger_body FROM all_triggers "+
                    "WHERE owner=? AND trigger_name=?"+(r.ownerTable.isEmpty() ? "" : " AND table_owner=owner AND table_name=?"),
                    new String[]{"所属模式","所属表","触发方式","事件","状态","触发器体"},r.ownerTable.isEmpty()
                        ? new String[]{m.schema,r.table} : new String[]{m.schema,r.table,r.ownerTable});
            // YashanDB returns a single CLOB. Oracle and DM return numbered lines.
            StringBuilder text = new StringBuilder();
            m.select("SELECT text FROM all_source WHERE owner=? AND name=? AND type=?"+
                (m.db.engine.equals("yashandb") ? "" : " ORDER BY line"),row -> {
                    String line = row.getString(1);
                    if (line != null) {
                        if (text.length()+line.length()>Wire.JSON_BUDGET) throw new SQLException("对象源代码超出传输限制");
                        text.append(line);
                        if (!line.endsWith("\n")) text.append('\n');
                    }
                    return true;
                },m.schema,r.table,kind);
            return text.length() == 0 ? null : text.toString().strip();
        }
        if (trigger) {
            if (r.ownerTable.isEmpty()) return null;
            // A multi-event trigger can have several rows for the same table.
            String scope = m.db.engine.equals("iris") ? "table_schema=? AND table_name=?" :
                "trigger_schema=? AND event_object_table=?";
            StringJoiner lines = new StringJoiner("\n");
            m.select("SELECT event_manipulation,action_timing,action_orientation,action_statement "+
                "FROM information_schema.triggers WHERE "+scope+" AND trigger_name=? ORDER BY event_manipulation",row -> {
                    lines.add(describe(row,new String[]{"事件","触发时机","触发级别","操作"}));
                    if (lines.length()>Wire.JSON_BUDGET) throw new SQLException("触发器详情超出传输限制");
                    return true;
                },m.schema,r.ownerTable,r.table);
            return lines.length()==0 ? null : lines.toString();
        }
        if (pgCatalog(m)) return pgLoad(m,false);
        return one(m,"SELECT data_type,external_language,sql_data_access,routine_definition "+
            "FROM information_schema.routines WHERE routine_schema=? AND routine_name=? AND routine_type=?"+
            (r.specificName.isEmpty() ? "" : " AND specific_name=?"),
            new String[]{"返回类型","语言","数据访问","例程体"},r.specificName.isEmpty()
                ? new String[]{m.schema,r.table,kind} : new String[]{m.schema,r.table,kind,r.specificName});
    }

    private static String one(Metadata m, String sql, String[] labels, String... values) throws SQLException {
        List<String> rows = new ArrayList<>(1);
        m.select(sql,row -> {
            if (!rows.isEmpty()) throw new SQLException("存在多个同名对象，请选择具体重载后重试");
            rows.add(labels.length == 0 ? row.getString(1) : describe(row,labels));
            return true;
        },values);
        return rows.isEmpty() ? null : rows.get(0);
    }

    private static String describe(ResultSet row, String[] labels) throws SQLException {
        StringJoiner lines = new StringJoiner("\n");
        for (int i=0; i<labels.length; i++) {
            String value = row.getString(i+1);
            if (value != null && !value.isBlank()) lines.add(labels[i]+"  "+value.strip());
        }
        return lines.toString();
    }
}
