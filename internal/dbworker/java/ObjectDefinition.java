import java.sql.*;
import java.util.*;
import java.util.regex.*;

// Object identifiers come from the selected catalog row. Never guess which
// overload or owning table was meant, or fall back to a same-named table.
final class ObjectDefinition {
    static Reply load(Metadata m) throws SQLException {
        Request r = m.req;
        DbSession db = m.db;
        String kind = r.objectType;
        if (!db.objectKinds.contains(kind) || !db.metadata.definitionKinds().contains(kind))
            throw new SQLException("当前驱动不支持此类对象的创建语句","0A000");
        if (db.hasCatalogParent()) return AnalyticFunctions.definition(m);
        if (kind.equals("GLOBAL FUNCTION") && (db.engine.equals("mysql") || db.engine.equals("mariadb")))
            return MySqlRoutines.globalDetails(m);
        if (db.engine.equals("trino")) return RoutineDetails.trino(m);
        if (db.engine.equals("duckdb") && kind.equals("FUNCTION")) return DuckDB.function(m);
        String sql;
        try {
            sql = source(m,kind);
        } catch (SQLException failure) {
            m.op.check();
            // Never try a second query in a failed transaction or after an
            // ambiguous selection or a local scope/identity check failed.
            if (!RoutineDetails.canFallback(m,failure) ||
                    (failure.getSQLState() == null && failure.getErrorCode() == 0))
                throw failure;
            try {
                String details = RoutineDetails.describe(m);
                if (details != null && !details.isBlank()) return RoutineDetails.reply(details);
            } catch (SQLException unavailable) {
                m.op.check();
                failure.addSuppressed(unavailable);
            }
            throw failure;
        }
        if (sql == null || sql.isBlank()) {
            if (!RoutineDetails.isRoutine(kind))
                throw new SQLException("没有可用的创建语句，请检查对象名称和查看权限");
            return RoutineDetails.reply(RoutineDetails.describe(m));
        }
        if (Wire.jsonBytes(sql) > Wire.JSON_BUDGET) throw new SQLException("DDL 超出传输限制");
        Reply out = new Reply();
        out.ddl = sql.strip();
        if ((db.mysql || db.engine.equals("sqlserver")) && kind.equals("INDEX"))
            out.message = "根据表的索引信息重建，存储参数和其他属性可能不完整";
        else if (db.engine.equals("postgresql") && (kind.equals("TYPE") || kind.equals("EXTENSION")))
            out.message = "根据 PostgreSQL 系统目录重建，权限、依赖和存储属性可能不完整";
        out.nativeDDL = out.message == null;
        return out;
    }

    private static String source(Metadata m, String kind) throws SQLException {
        DbSession db = m.db;
        Request r = m.req;
        return switch (db.engine) {
            case "oracle","dm","yashandb" -> oracle(m,kind);
            case "postgresql","opengauss","gaussdb","vastbase","kingbase" -> postgres(m,kind);
            case "mysql","mariadb","oceanbase","tidb" -> {
                if (kind.equals("INDEX")) yield mysqlIndex(m);
                MySqlRoutines.checkIdentity(m);
                // SHOW CREATE returns sql_mode, time_zone etc. in different
                // positions. Only the allowlisted kind is interpolated.
                int column = switch (kind) { case "EVENT" -> 4; case "SEQUENCE" -> 2; default -> 3; };
                yield m.scalar("SHOW CREATE " + kind + " " + db.qualified(r),column);
            }
            case "sqlserver" -> sqlServer(m,kind);
            case "db2" -> db2(m,kind);
            case "duckdb" -> DuckDB.definition(m);
            case "generic","h2","hive","tdengine","iotdb","iris","gbase","shenzhou" -> null;
            case "sqlite" -> m.scalar("SELECT sql FROM " + db.quote(m.catalog) +
                ".sqlite_schema WHERE type=? AND name=? AND (?='' OR tbl_name=?)",1,
                kind.toLowerCase(Locale.ROOT),r.table,r.ownerTable,r.ownerTable);
            case "clickhouse" -> m.scalar("SELECT create_query FROM system.functions WHERE name=? AND origin='SQLUserDefined'",1,r.table);
            default -> throw ObjectCatalog.unsupported();
        };
    }

    private static String mysqlIndex(Metadata m) throws SQLException {
        String table = m.db.qualified(m.catalog,"",m.req.ownerTable);
        String ddl = m.scalar("SHOW CREATE TABLE "+table,2);
        if (ddl == null) return null;
        // Reuse the server's complete index clause, preserving expression
        // keys, prefix lengths and descending columns.
        String key = m.req.table.equals("PRIMARY") ? "PRIMARY KEY" :
            "(?:(?:UNIQUE|FULLTEXT|SPATIAL) )?KEY "+Pattern.quote(m.db.quote(m.req.table));
        Pattern clause = Pattern.compile("(?m)^\\h+("+key+"\\h+\\(.+\\)[^\\r\\n]*?)\\h*,?\\h*$");
        Matcher row = clause.matcher(ddl);
        return row.find() ? "ALTER TABLE "+table+" ADD "+row.group(1) : null;
    }

    private static String oracle(Metadata m, String kind) throws SQLException {
        CatalogDefinition.checkContext(m);
        String name = m.req.table;
        if (kind.equals("TRIGGER") && !m.req.ownerTable.isEmpty() &&
            m.scalar("SELECT trigger_name FROM all_triggers WHERE owner=? AND trigger_name=? AND table_owner=? AND table_name=?",
                1,m.schema,name,m.schema,m.req.ownerTable) == null) return null;
        boolean oracle = m.db.engine.equals("oracle");
        // Oracle's PACKAGE and TYPE return the specification and body as a
        // single CLOB. The catalog rows identify the specification only.
        String type = oracle && (kind.equals("PACKAGE") || kind.equals("TYPE")) ? kind+"_SPEC" : kind.replace(' ','_');
        String sql = m.scalar("SELECT DBMS_METADATA.GET_DDL(?, ?, ?) FROM DUAL",1,type,name,m.schema);
        if (!oracle || sql == null) return sql;
        String qualified = m.db.qualified("",m.schema,name);
        if (kind.equals("FUNCTION") || kind.equals("PROCEDURE")) {
            // 19.3 can duplicate the unquoted routine name after its
            // qualified header when the source ends with END <name>;.
            // Match that exact header only, never replace in the body.
            String prefix = "(?i)^\\s*CREATE\\s+OR\\s+REPLACE\\s+(?:(?:NON)?EDITIONABLE\\s+)?"
                + kind+"\\s+"+Pattern.quote(qualified);
            Matcher duplicate = Pattern.compile("("+prefix+")\\s+"+Pattern.quote(name)+"(?=\\s|\\()").matcher(sql);
            if (duplicate.find() && !name.equalsIgnoreCase("AS") && !name.equalsIgnoreCase("IS"))
                return duplicate.group(1)+sql.substring(duplicate.end());
        }
        if (kind.equals("TRIGGER")) {
            // Oracle appends a second SQL statement without a SQL*Plus slash.
            // CREATE defaults to ENABLE. Keep a disabled trigger's ALTER
            // separate so it is never parsed as part of the PL/SQL block.
            String suffix = "\nALTER TRIGGER "+qualified+" ";
            String ddl = sql.stripTrailing();
            if (ddl.endsWith(suffix+"ENABLE")) return ddl.substring(0,ddl.length()-suffix.length()-6);
            if (ddl.endsWith(suffix+"DISABLE"))
                return ddl.substring(0,ddl.length()-suffix.length()-7)+"\n/"+suffix+"DISABLE;";
        }
        return sql;
    }

    private static String postgres(Metadata m, String kind) throws SQLException {
        // pg_get_triggerdef handles table triggers only. Show the event,
        // tag filter and function as read-only metadata instead.
        if (kind.equals("EVENT TRIGGER")) return null;
        if (kind.equals("EXTENSION")) {
            return m.scalar("""
                SELECT pg_catalog.format('CREATE EXTENSION %I WITH SCHEMA %I VERSION %L',
                       e.extname,n.nspname,e.extversion)
                  FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid=e.extnamespace
                 WHERE e.extname=?
                """,1,m.req.table);
        }
        CatalogDefinition.checkContext(m);
        Request r = m.req;
        return switch (kind) {
            case "TYPE" -> m.scalar("""
                SELECT CASE t.typtype
                  WHEN 'e' THEN pg_catalog.format('CREATE TYPE %I.%I AS ENUM (%s)',n.nspname,t.typname,
                    (SELECT pg_catalog.string_agg(pg_catalog.quote_literal(e.enumlabel),', ' ORDER BY e.enumsortorder)
                       FROM pg_catalog.pg_enum e WHERE e.enumtypid=t.oid))
                  WHEN 'c' THEN pg_catalog.format('CREATE TYPE %I.%I AS (%s)',n.nspname,t.typname,
                    (SELECT pg_catalog.string_agg(pg_catalog.format('%I %s',a.attname,
                      pg_catalog.format_type(a.atttypid,a.atttypmod)),', ' ORDER BY a.attnum)
                       FROM pg_catalog.pg_attribute a WHERE a.attrelid=t.typrelid AND a.attnum>0 AND NOT a.attisdropped))
                  WHEN 'd' THEN pg_catalog.format('CREATE DOMAIN %I.%I AS %s%s%s%s',n.nspname,t.typname,
                    pg_catalog.format_type(t.typbasetype,t.typtypmod), ' DEFAULT '||t.typdefault,
                    CASE WHEN t.typnotnull THEN ' NOT NULL' END,
                    (SELECT pg_catalog.string_agg(pg_catalog.format(' CONSTRAINT %I %s',c.conname,
                      pg_catalog.pg_get_constraintdef(c.oid)),'' ORDER BY c.conname)
                       FROM pg_catalog.pg_constraint c WHERE c.contypid=t.oid))
                  END
                  FROM pg_catalog.pg_type t JOIN pg_catalog.pg_namespace n ON n.oid=t.typnamespace
                  LEFT JOIN pg_catalog.pg_class rel ON rel.oid=t.typrelid
                 WHERE n.nspname=? AND t.typname=? AND (t.typtype IN ('e','d') OR rel.relkind='c')
                """,1,m.schema,r.table);
            case "INDEX" -> m.scalar("SELECT indexdef FROM pg_catalog.pg_indexes WHERE schemaname=? "+
                "AND indexname=? AND (?='' OR tablename=?)",1,m.schema,r.table,r.ownerTable,r.ownerTable);
            case "TRIGGER" -> {
                if (r.ownerTable.isEmpty()) throw new SQLException("请指定触发器所属的表");
                if (m.db.cockroach)
                    yield m.scalar("SHOW CREATE TRIGGER "+m.db.quote(r.table)+" ON "+
                        m.db.qualified("",m.schema,r.ownerTable),2);
                yield m.scalar("SELECT pg_catalog.pg_get_triggerdef(t.oid) FROM pg_catalog.pg_trigger t "+
                    "JOIN pg_catalog.pg_class c ON c.oid=t.tgrelid JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace "+
                    "WHERE n.nspname=? AND c.relname=? AND t.tgname=? AND NOT t.tgisinternal",1,m.schema,r.ownerTable,r.table);
            }
            default -> VendorRoutines.pgLoad(m,true);
        };
    }

    private static String sqlServer(Metadata m, String kind) throws SQLException {
        if (kind.equals("INDEX")) return new EnterpriseDefinition(m).sqlServerIndex();
        return VendorRoutines.sqlServer(m,true);
    }

    private static String db2(Metadata m, String kind) throws SQLException {
        CatalogDefinition.checkContext(m);
        return VendorRoutines.db2(m,true);
    }

}
