import java.io.*;
import java.lang.reflect.*;
import java.nio.charset.StandardCharsets;
import java.sql.*;
import java.util.*;

// Exercise list/definition lookup and read-only fallbacks without requiring
// each vendor's JDBC jar or a running database on the build machine.
final class VendorRoutineChecks {
    private static final List<String> params = new ArrayList<>();
    private static String sql;

    private static <T> T proxy(Class<T> api, InvocationHandler handler) {
        return api.cast(Proxy.newProxyInstance(api.getClassLoader(),new Class<?>[]{api},handler));
    }

    private static Metadata fixture(String engine, String kind, String owner, String specific, String[]... rows)
            throws IOException {
        DbSession db = new DbSession();
        db.engine = engine;
        db.catalog = DbSession.isMySQL(engine) ? "wsdev" : "";
        db.schema = "app";
        db.metadata = MetadataAdapter.forEngine(engine);
        db.objectKinds = Set.of("FUNCTION","PROCEDURE","TRIGGER","SERVER TRIGGER","DATABASE TRIGGER");
        if (DbSession.isPg(engine) && !engine.equals("postgresql")) {
            // Simulate both catalog shapes, independently of JDBC versions.
            boolean record = !engine.equals("kingbase");
            db.pgRoutineSource = VendorRoutines.PgSource.detect(Set.of("prokind",record ? "proisagg" : "pg_indexes",
                "pg_get_function_identity_arguments:text","pg_get_function_result:text",
                record ? "pg_get_functiondef:record" : "pg_get_functiondef:text"));
        }
        db.conn = proxy(Connection.class,(c,method,args) -> {
            if (method.getName().equals("prepareStatement")) sql = (String)args[0];
            else if (!method.getName().equals("createStatement")) throw new AssertionError(method);
            params.clear();
            return proxy(PreparedStatement.class,(s,call,a) -> {
                if (call.getName().equals("setString")) params.add((String)a[1]);
                else if (call.getName().equals("executeQuery")) {
                    if (a != null) sql = (String)a[0];
                    int[] index = {-1};
                    return proxy(ResultSet.class,(rs,get,v) -> switch (get.getName()) {
                        case "next" -> ++index[0]<rows.length;
                        case "getString" -> rows[index[0]][(int)v[0]-1];
                        case "getMetaData" -> proxy(ResultSetMetaData.class,(md,field,idx) -> switch (field.getName()) {
                            case "getColumnCount" -> rows[index[0]].length;
                            case "getColumnLabel" -> "field"+idx[0];
                            default -> throw new AssertionError(field);
                        });
                        case "close" -> null;
                        default -> throw new AssertionError(get);
                    });
                } else if (!call.getName().equals("close")) throw new AssertionError(call);
                return null;
            });
        });
        ByteArrayOutputStream bytes = new ByteArrayOutputStream();
        DataOutputStream out = new DataOutputStream(bytes);
        out.writeInt(0);
        out.writeInt(1);
        out.writeByte(0);
        for (String field : List.of("ddl","","","app","demo",kind,"","",owner,specific)) {
            byte[] data = field.getBytes(StandardCharsets.UTF_8);
            out.writeInt(data.length);
            out.write(data);
        }
        out.writeInt(10);
        for (int i=0;i<5;i++) out.writeInt(0);
        byte[] frame = bytes.toByteArray();
        java.nio.ByteBuffer.wrap(frame).putInt(frame.length-4);
        Request request = new Request(new Wire(new DataInputStream(new ByteArrayInputStream(frame))));
        return new Metadata(db,new Operation(1),request);
    }

    public static void main(String[] args) throws Exception {
        if (!"(bigint,decimal(12,3))".equals(RoutineDetails.trinoSignature(
                "CREATE FUNCTION c.s.\"f(\"(x bigint, \"a,b\" decimal(12, 3))\nRETURNS bigint")) ||
                !"()".equals(RoutineDetails.trinoSignature("CREATE FUNCTION c.s.demo()\nRETURNS integer")) ||
                RoutineDetails.trinoSignature("CREATE FUNCTION c.s.demo(bigint)") != null)
            throw new AssertionError("Trino overload matching");
        for (String engine : List.of("mysql","mariadb")) {
            boolean legacy = engine.equals("mariadb");
            Metadata m = fixture(engine,"GLOBAL FUNCTION","","",new String[]{"demo",legacy ? "2" : "INTEGER","aggregate"});
            m.db.objectKinds = Set.of("GLOBAL FUNCTION");
            m.db.mysqlFunctions = MySqlRoutines.detect(m.db);
            String projection = legacy ? "SELECT name,ret,type FROM mysql.func" :
                "SELECT UDF_NAME,UDF_RETURN_TYPE,UDF_TYPE FROM performance_schema.user_defined_functions";
            if (!sql.equals(projection+" WHERE 1=0")) throw new AssertionError(sql);
            MySqlRoutines.globals(m);
            DbObject udf = m.out.objects.get(0);
            if (!udf.catalog().isEmpty() || !udf.schema().isEmpty() || !udf.type().equals("GLOBAL FUNCTION") ||
                !udf.name().equals("demo") || !sql.startsWith(projection+" ORDER BY ")) throw new AssertionError(udf);
            Reply info = ObjectDefinition.load(m);
            if (info.nativeDDL || info.ddl != null || !info.message.contains("aggregate → INTEGER") ||
                !params.equals(List.of("demo")) || !sql.startsWith(projection+" WHERE ")) throw new AssertionError(sql);
            m.db.conn = proxy(Connection.class,(c,method,a) -> { throw new SQLException("denied","42000",1142); });
            if (m.db.metadata.discover(m.db,new String[]{"GLOBAL FUNCTION"},"8.4.0").contains("GLOBAL FUNCTION"))
                throw new AssertionError(engine+" exposed inaccessible UDF catalog");
        }
        for (String engine : List.of("tdengine","iotdb")) {
            Reply info = ObjectDefinition.load(fixture(engine,"FUNCTION","","",
                new String[]{"other","wrong"},new String[]{"demo","DOUBLE"}));
            if (info.nativeDDL || info.ddl != null || !info.message.contains("DOUBLE") || info.message.contains("wrong"))
                throw new AssertionError(engine+" wrong function details");
            if (engine.equals("tdengine") ? !sql.contains("ins_functions WHERE name='demo' LIMIT 1") ||
                    sql.contains("func_body") || sql.contains("*") : !sql.equals("SHOW FUNCTIONS"))
                throw new AssertionError("unexpected metadata query "+sql);
        }
        Metadata udf = fixture("duckdb","FUNCTION","","scalar [INTEGER]",
            new String[]{"scalar [INTEGER]","BIGINT","example",null});
        if (!ObjectDefinition.load(udf).message.contains("BIGINT")) throw new AssertionError("non-macro DuckDB function");
        for (SQLException e : List.of(new SQLTimeoutException(),new SQLRecoverableException(),
                new SQLException("disconnect","08006"),new SQLException("cancel","57014")))
            if (RoutineDetails.canFallback(udf,e)) throw new AssertionError("retried "+e);
        // An EXECUTE-only account can see the routine's name and types
        // even when SHOW CREATE and the routine body are unavailable.
        for (String engine : List.of("mysql","mariadb","oceanbase")) {
            Metadata fn = fixture(engine,"FUNCTION","","demo",
                new String[]{"demo","bigint","YES","NO SQL","limited",null});
            Reply info = RoutineDetails.reply(RoutineDetails.describe(fn));
            if (info.nativeDDL || info.ddl != null || !info.message.contains("bigint") ||
                    !params.equals(List.of("wsdev","FUNCTION","demo")))
                throw new AssertionError(engine+" missing limited routine metadata");
            Metadata trigger = fixture(engine,"TRIGGER","orders","",
                new String[]{"archive","AFTER","DELETE","wrong"},new String[]{"orders","BEFORE","INSERT","expected"});
            String details = RoutineDetails.describe(trigger);
            if (!details.contains("BEFORE INSERT") || !details.contains("expected") || details.contains("wrong") ||
                    !params.equals(List.of("wsdev","demo")))
                throw new AssertionError(engine+" missing trigger identity");
            Metadata stale = fixture(engine,"PROCEDURE","","demo",new String[]{"other","","NO","READS SQL DATA",null,"wrong"});
            if (RoutineDetails.describe(stale) != null) throw new AssertionError(engine+" mismatched routine");
            try {
                ObjectDefinition.load(fixture(engine,"FUNCTION","","stale",new String[]{"demo"}));
                throw new AssertionError(engine+" accepted a mismatched routine");
            } catch (SQLException expected) {
                if (!sql.startsWith("SELECT specific_name FROM information_schema.routines ") ||
                        !params.equals(List.of("wsdev","FUNCTION","demo"))) throw expected;
            }
            // SHOW CREATE TRIGGER addresses a trigger by schema and name
            // alone. A trigger re-created on another table is a new object.
            try {
                ObjectDefinition.load(fixture(engine,"TRIGGER","orders","",new String[]{"archive"}));
                throw new AssertionError(engine+" accepted a trigger on another table");
            } catch (SQLException expected) {
                if (!sql.startsWith("SELECT event_object_table FROM information_schema.triggers ") ||
                        !params.equals(List.of("wsdev","demo"))) throw expected;
            }
        }
        for (String engine : List.of("gaussdb","opengauss","postgresql","vastbase","kingbase")) {
            Metadata list = fixture(engine,"PROCEDURE","","",
                new String[]{"demo","777","integer"},new String[]{"demo","778","text"});
            if (!VendorRoutines.pgCatalog(list)) throw new AssertionError("missing pg_proc in "+engine);
            VendorRoutines.pgList(list);
            if (!sql.contains("p.prokind='p'") || !sql.contains("LIMIT") || !sql.contains("has_function_privilege") ||
                !list.out.objects.get(1).specificName().equals("demo_778"))
                throw new AssertionError("procedures lost in "+engine);
            Reply ddl = ObjectDefinition.load(fixture(engine,"PROCEDURE","","demo_778",new String[]{"CREATE PROCEDURE demo"}));
            if (!ddl.nativeDDL || !params.equals(List.of("app","demo","demo_778")) || !sql.contains("has_function_privilege") ||
                sql.contains(").definition") == Set.of("postgresql","kingbase").contains(engine))
                throw new AssertionError("incorrect native definition in "+engine);
            try {
                ObjectDefinition.load(fixture(engine,"FUNCTION","","",new String[]{"first"},new String[]{"second"}));
                throw new AssertionError("accepted ambiguous overload");
            } catch (SQLException expected) {
                if (!expected.getMessage().contains("重载") || !sql.endsWith(" LIMIT 2")) throw expected;
            }
        }
        Metadata limited = fixture("kingbase","FUNCTION","","",
            new String[]{"pg_roles"},new String[]{"pg_tablespace"},new String[]{"pg_indexes"});
        Connection accessible = limited.db.conn;
        limited.db.conn = proxy(Connection.class,(c,call,a) -> proxy(Statement.class,(s,method,args2) -> {
            if (method.getName().equals("close")) return null;
            if (args2[0].toString().contains("pg_proc")) throw new SQLException("denied","42501");
            return accessible.createStatement().executeQuery(args2[0].toString());
        }));
        String[] catalogs = {"INDEX","ROLE","TABLESPACE","FUNCTION"};
        if (!limited.db.metadata.discover(limited.db,catalogs,"").equals(Set.of(catalogs)) ||
                limited.db.pgRoutineSource != VendorRoutines.PgSource.LEGACY)
            throw new AssertionError("restricted pg_proc hid unrelated catalogs");
        Metadata legacy = fixture("kingbase","FUNCTION","","demo_1",new String[]{"CREATE FUNCTION demo"});
        legacy.db.pgRoutineSource = VendorRoutines.PgSource.detect(Set.of("pg_roles","pg_get_functiondef:text",
            "pg_get_function_identity_arguments:text","pg_get_function_result:text"));
        if (VendorRoutines.pgCatalog(legacy) || !ObjectDefinition.load(legacy).nativeDDL ||
            !sql.contains("information_schema.routines") || !sql.endsWith(" LIMIT 2"))
            throw new AssertionError("legacy routine lookup");
        Metadata oldPg = fixture("postgresql","FUNCTION","","demo_1",new String[]{null});
        oldPg.db.objectKinds = Set.of("FUNCTION");
        oldPg.db.transaction = true;
        if (VendorRoutines.pgLoad(oldPg,true) != null || !sql.contains("CASE WHEN NOT EXISTS") ||
                !sql.contains("pg_catalog.pg_aggregate") || sql.contains("prokind"))
            throw new AssertionError("legacy aggregate must not abort a transaction");
        Reply iris = ObjectDefinition.load(fixture("iris","FUNCTION","","demo_1",
            new String[]{"INTEGER",null,"READS SQL DATA","RETURN 1"}));
        if (iris.ddl != null || iris.nativeDDL || !iris.message.contains("RETURN 1") ||
            !params.equals(List.of("app","demo","FUNCTION","demo_1"))) throw new AssertionError("IRIS source");
        Reply trigger = ObjectDefinition.load(fixture("iris","TRIGGER","orders","",
            new String[]{"INSERT","AFTER","ROW","action"}));
        if (!trigger.message.contains("INSERT") || !sql.contains("table_schema=? AND table_name=?") ||
            !params.equals(List.of("app","orders","demo"))) throw new AssertionError("IRIS table scope");
        Metadata hosted = fixture("sqlserver","DATABASE TRIGGER","","");
        hosted.db.conn = proxy(Connection.class,(c,method,a) -> { throw new SQLException("unavailable","42000"); });
        if (!hosted.db.metadata.discover(hosted.db,new String[]{"SERVER TRIGGER","DATABASE TRIGGER","TRIGGER"},"")
                .equals(Set.of("DATABASE TRIGGER","TRIGGER"))) throw new AssertionError("server trigger capability");
        for (String kind : List.of("DATABASE TRIGGER","SERVER TRIGGER")) {
            Reply ddl = ObjectDefinition.load(fixture("sqlserver",kind,"","",new String[]{"CREATE TRIGGER demo"}));
            if (!ddl.nativeDDL || sql.contains("server_sql_modules") != kind.startsWith("SERVER") ||
                sql.contains("parent_class=0") != kind.startsWith("DATABASE")) throw new AssertionError(kind);
        }
        for (String kind : List.of("DATABASE TRIGGER","SERVER TRIGGER","TRIGGER","PROCEDURE","FUNCTION")) {
            Metadata restricted = fixture("sqlserver",kind,kind.equals("TRIGGER") ? "orders" : "","",
                new String[]{"SQL","0","created","modified"});
            if (!VendorRoutines.details(restricted).contains("SQL") || sql.contains("sql_modules"))
                throw new AssertionError("metadata still requires access to module source for "+kind);
        }
        String source = VendorRoutines.details(fixture("oracle","PROCEDURE","","",
            new String[]{"PROCEDURE demo IS"},new String[]{"BEGIN NULL; END;"}));
        if (!sql.contains("ORDER BY line") || !source.contains("IS\nBEGIN")) throw new AssertionError("Oracle source order");
        String description = VendorRoutines.details(fixture("db2","FUNCTION","","demo_3",new String[]{"JAVA","2","Y","Y"}));
        if (!description.contains("JAVA") || sql.contains("?=''") ||
            !params.equals(List.of("app","demo","F","demo_3"))) throw new AssertionError("Db2 overload");
        for (String kind : List.of("TRIGGER","PROCEDURE")) {
            String table = kind.equals("TRIGGER") ? "orders" : "";
            Reply ddl = ObjectDefinition.load(fixture("db2",kind,table,table.isEmpty() ? "demo_3" : "",
                new String[]{"CREATE "+kind+" demo"}));
            if (!ddl.nativeDDL || sql.contains("?=''") || !params.contains(table.isEmpty() ? "demo_3" : table))
                throw new AssertionError("Db2 exact lookup");
        }
        Metadata builtin = fixture("postgresql","FUNCTION","","demo_1",new String[]{"demo"});
        builtin.db.cockroach = true;
        if (VendorRoutines.pgLoad(builtin,true) != null) throw new AssertionError("bare function name is not DDL");
        Metadata cr = fixture("postgresql","FUNCTION","","");
        cr.db.cockroach = true;
        Connection connection = cr.db.conn;
        cr.db.conn = proxy(Connection.class,(c,method,a) ->
            method.getName().equals("getMetaData") ? null : connection.createStatement());
        String[] candidates = {"FUNCTION","PROCEDURE","TRIGGER"};
        cr.db.objectKinds = cr.db.metadata.discover(cr.db,candidates,"v23.1.8");
        if (!cr.db.objectKinds.equals(Set.of("FUNCTION")) || VendorRoutines.pgCatalog(cr) ||
                !cr.db.metadata.discover(cr.db,candidates,"v23.2.0").equals(Set.of("FUNCTION","PROCEDURE")) ||
                !cr.db.metadata.discover(cr.db,candidates,"v24.3.0").equals(Set.of(candidates)))
            throw new AssertionError("CockroachDB version boundaries");
    }
}
