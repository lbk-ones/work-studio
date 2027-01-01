import java.sql.*;
import java.util.*;
import java.util.regex.Pattern;

// Doris (including SelectDB) and StarRocks expose database and global UDFs
// separately. Plain SHOW FUNCTIONS collapses overloads and omits the latter.
final class AnalyticFunctions {
    private static final String GLOBAL = "GLOBAL FUNCTION";
    private static final Pattern SIMPLE = Pattern.compile("[A-Za-z_][A-Za-z0-9_]*");
    private static final Pattern TYPES = Pattern.compile("\\([A-Za-z0-9_.,<>(): ]*\\)");

    private static void checkScope(Metadata m) throws SQLException {
        if (GLOBAL.equals(m.req.objectType)) return;
        if (!m.localMetadata() || m.catalog.isEmpty() ||
                !(m.req.objectType.equals("FUNCTION") || m.req.objectType.equals("PROCEDURE") && m.db.engine.equals("doris")))
            throw ObjectCatalog.unsupported();
    }

    static void list(Metadata m) throws SQLException {
        checkScope(m);
        if (m.req.objectType.equals("PROCEDURE")) {
            procedures(m);
            return;
        }
        boolean global = GLOBAL.equals(m.req.objectType);
        functions(m, false, fn -> m.add(new DbObject(global ? "" : m.catalog, global ? "" : m.schema,
            fn.name, m.req.objectType, fn.description(), "", fn.signature)));
    }

    private record Function(String name, String signature, String result, String type) {
        String description() {
            return signature + (result.isBlank() ? "" : " → " + result) + (type.isBlank() ? "" : " · " + type);
        }
    }

    @FunctionalInterface private interface Each { boolean accept(Function fn) throws SQLException; }

    private static void functions(Metadata m, boolean detail, Each each) throws SQLException {
        String sql = GLOBAL.equals(m.req.objectType)
            ? m.db.engine.equals("starrocks") ? "SHOW FULL GLOBAL FUNCTIONS" : "SHOW GLOBAL FULL FUNCTIONS"
            : "SHOW FULL FUNCTIONS FROM " + m.db.quote(m.catalog);
        // LIKE is only a prefilter. Underscores are wildcards, so always
        // compare both the name and the exact signature after fetching.
        if (detail && SIMPLE.matcher(m.req.table).matches()) sql += " LIKE '" + m.req.table + "'";
        m.select(sql, row -> {
            String signature = row.getString("Signature");
            int split = signature == null ? -1 : signature.indexOf('(');
            if (split <= 0) return true;
            String name = signature.substring(0,split).strip();
            if (detail && (!name.equals(m.req.table) ||
                    !m.req.specificName.isEmpty() && !m.req.specificName.equals(signature))) return true;
            // Properties may contain artifact URLs and credentials.
            return each.accept(new Function(name,signature,Objects.toString(row.getString("Return Type"),""),
                Objects.toString(row.getString("Function Type"),"")));
        });
    }

    // SelectDB 2.1 only returns DbId and can ignore SHOW's WHERE filter.
    // Resolve the ID only on those servers and only for a nonempty listing.
    private static void procedures(Metadata m) throws SQLException {
        String sql = "SHOW PROCEDURE STATUS";
        if (SIMPLE.matcher(m.catalog).matches()) sql += " WHERE Db = '" + m.catalog + "'";
        try (Statement statement = m.db.conn.createStatement()) {
            m.op.watch(statement);
            try (ResultSet rows = statement.executeQuery(sql)) {
                if (hasColumn(rows,"DbName")) {
                    m.eachRow(rows,row -> procedure(m,row,"DbName",m.catalog));
                    return;
                }
                if (!rows.next()) return;
            }
        }
        String[] id = {null};
        m.select("SHOW PROC '/dbs'", row -> {
            if (!m.catalog.equals(row.getString("DbName"))) return true;
            id[0] = row.getString("DbId");
            return false;
        });
        if (id[0] == null) throw new SQLException("无法确认存储过程所属数据库，请检查数据库名称和查看权限");
        m.select(sql,row -> procedure(m,row,"DbId",id[0]));
    }

    private static boolean procedure(Metadata m, ResultSet row, String scope, String expected) throws SQLException {
        // SHOW PROCEDURE STATUS can enumerate all catalogs. A matching
        // database name (or legacy database ID) is only local in catalog 0.
        if (!"0".equals(row.getString("CatalogId")) || !expected.equals(row.getString(scope)) ||
                !Objects.toString(row.getString("PackageName"),"").isBlank())
            return true;
        return m.add(m.catalog,m.schema,row.getString("ProcedureName"),"PROCEDURE","");
    }

    private static boolean hasColumn(ResultSet row, String key) throws SQLException {
        ResultSetMetaData md = row.getMetaData();
        for (int i = 1; i <= md.getColumnCount(); i++)
            if (key.equalsIgnoreCase(md.getColumnLabel(i))) return true;
        return false;
    }

    static Reply definition(Metadata m) throws SQLException {
        checkScope(m);
        Request r = m.req;
        boolean global = GLOBAL.equals(r.objectType);
        String name = (global ? "" : m.db.quote(m.catalog) + ".") + m.db.quote(r.table);
        if (r.objectType.equals("PROCEDURE")) {
            String sql = create(m,"SHOW CREATE PROCEDURE " + name,"Create Procedure",null);
            if (sql == null || sql.isBlank()) throw new SQLException("无法读取存储过程，请检查名称、数据库及查看权限");
            return ddl(sql);
        }
        Function[] match = {null};
        functions(m,true,fn -> {
            if (match[0] != null) throw new SQLException("函数存在多个重载，请刷新后选择具体签名");
            match[0] = fn;
            return r.specificName.isEmpty();
        });
        Function fn = match[0];
        if (fn == null) throw new SQLException("指定的函数签名不存在，请刷新函数列表");
        // Doris can silently resolve even a qualified SHOW CREATE FUNCTION
        // against the current database. Never return that namesake's SQL.
        if (!global && m.db.engine.equals("doris") && !m.catalog.equals(m.db.catalog))
            return details(fn,"请切换到该数据库后查看创建语句");
        // The type list is read back from the server, never copied from a
        // request. Nested decimal precision and complex types are allowed.
        String types = fn.signature.substring(fn.signature.indexOf('('));
        if (!safeTypes(types)) return details(fn,"当前参数类型仅支持查看签名");
        String sql = null;
        try {
            sql = create(m,"SHOW CREATE " + (global ? "GLOBAL " : "") + "FUNCTION " + name + types,
                "Create Function",fn.signature);
        } catch (SQLException e) {
            m.op.check();
            if (!RoutineDetails.canFallback(m,e)) throw e;
        }
        return sql == null || sql.isBlank() ? details(fn,"服务端未返回创建语句，请检查版本和查看权限") : ddl(sql);
    }

    // StarRocks returns just the DDL, Doris prepends a signature.
    private static String create(Metadata m, String sql, String label, String signature) throws SQLException {
        String[] source = {null};
        m.select(sql, row -> {
            if (signature != null && hasColumn(row,"Function Signature") &&
                    !signature.equals(row.getString("Function Signature"))) return false;
            source[0] = row.getString(label);
            return false;
        });
        return source[0];
    }

    private static boolean safeTypes(String types) {
        if (!TYPES.matcher(types).matches()) return false;
        int depth = 0;
        for (int i = 0; i < types.length(); i++) {
            char c = types.charAt(i);
            if (c == '(') depth++;
            if (c == ')' && --depth == 0 && i != types.length()-1) return false;
        }
        return depth == 0;
    }

    private static Reply ddl(String sql) throws SQLException {
        if (Wire.jsonBytes(sql) > Wire.JSON_BUDGET) throw new SQLException("DDL 超出传输限制");
        Reply out = new Reply();
        out.ddl = sql.strip();
        out.nativeDDL = true;
        return out;
    }

    private static Reply details(Function fn, String note) throws SQLException {
        return RoutineDetails.reply(fn.description() + "\n" + note);
    }
}
