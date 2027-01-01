import java.io.*;
import java.nio.charset.StandardCharsets;
import java.nio.file.*;
import java.security.KeyStore;
import java.security.cert.*;
import java.sql.*;
import java.util.*;
import java.util.regex.*;

final class DbSession {
    Connection conn;
    String engine, password, catalog, schema;
    String compatibility = "";
    MetadataAdapter metadata;
    MySqlRoutines.Source mysqlFunctions;
    VendorRoutines.PgSource pgRoutineSource = VendorRoutines.PgSource.LEGACY;
    private String currentNamespace = "";
    Set<String> objectKinds;
    boolean canReadViewDependencies;
    private IdentifierDialect identifiers;
    boolean transaction, readOnly, mysql, sqlite, flight, dorisFE, cockroach, highgo;
    private final Map<String,PageSource> cursors = new HashMap<>();
    private String exportCursor;
    private boolean rollbackRequired;
    private final OracleScript oracleScript = new OracleScript();
    private static final Set<String> MYSQL = Set.of("mysql","mariadb","doris","starrocks","tidb","oceanbase","tdengine");
    // Their JDBC adapters may emulate MySQL metadata, but setting autocommit
    // to false does not guarantee that ROLLBACK undoes even a single INSERT.
    private static final Set<String> NO_JDBC_TX = Set.of("doris","starrocks","clickhouse","hive","trino","tdengine","iotdb");
    private static final Set<String> POSTGRES = Set.of("opengauss","gaussdb","kingbase","vastbase","postgresql");
    static boolean isMySQL(String engine) { return MYSQL.contains(engine); }
    static boolean isPg(String engine) { return POSTGRES.contains(engine); }
    boolean usesCatalog() { return identifiers.catalogOnly(); }
    boolean hasCatalogParent() { return engine.equals("doris") || engine.equals("starrocks"); }

    @FunctionalInterface interface Lookup<T> { T get() throws SQLException; }
    static <T> T optional(Lookup<T> lookup, T fallback) {
        try {
            T v = lookup.get();
            return v == null ? fallback : v;
        } catch (SQLException | UnsupportedOperationException | AbstractMethodError unsupported) {
            return fallback;
        }
    }

    Reply open(Wire data) throws Exception {
        engine = data.text();
        String className = data.text();
        String url = data.text();
        String database = data.text();
        String user = data.text();
        password = data.text();
        String trustedCertificate = data.text();
        readOnly = data.count(1) != 0;
        mysql = isMySQL(engine);
        sqlite = engine.equals("sqlite");
        flight = engine.equals("doris") && className.startsWith("org.apache.arrow.");
        dorisFE = engine.equals("doris") && className.equals("com.mysql.cj.jdbc.Driver");
        Properties props = new Properties();
        for (int i=data.count(128); i>0; i--) props.setProperty(data.text(),data.text());
        String[] candidates = data.row(false);
        String namespace = data.text(), quote = data.text();
        String productID = data.text();
        cockroach = productID.equals("cockroachdb");
        highgo = productID.equals("highgo");
        data.finish();
        metadata = MetadataAdapter.forEngine(engine);
        if (!user.isEmpty()) props.setProperty("user",user);
        if (!password.isEmpty()) props.setProperty("password",password);
        if (!trustedCertificate.isEmpty()) configureTrust(trustedCertificate,props);
        boolean irisTLS = engine.equals("iris") && url.endsWith("/:::true");
        if (irisTLS) Iris.configureTLS();
        if (engine.equals("postgresql")) {
            // pgJDBC's default readOnlyMode only covers explicit transactions.
            if (readOnly) props.setProperty("readOnlyMode","always");
            props.putIfAbsent("maxResultBuffer","32M");
            props.putIfAbsent("adaptiveFetch","true");
            props.putIfAbsent("adaptiveFetchMaximum",Integer.toString(Postgres.FETCH_ROWS));
            props.putIfAbsent("defaultRowFetchSize",Integer.toString(Postgres.FETCH_ROWS));
        }
        if (engine.equals("opengauss")) {
            // The -og driver's extended Statement parser splits semicolons
            // inside Dolphin backticks. Send the editor's already-delimited
            // statement intact and retain native binding for prepared SQL.
            props.putIfAbsent("preferQueryMode","extendedForPrepared");
        }
        // In YashanDB, DATE includes the time of day. Otherwise both JDBC
        // metadata and getString() silently discard hours, minutes and seconds.
        if (engine.equals("yashandb")) props.setProperty("mapDateToTimestamp","true");
        if (engine.equals("hive")) {
            Hive.checkRuntime(className);
            if (url.endsWith(";ssl=true")) HiveTLS.configure();
            props.putIfAbsent("hiveconf:hive.resultset.use.unique.column.names","false");
        }
        if (className.equals("com.mysql.cj.jdbc.Driver") && engine.equals("mysql"))
            props.putIfAbsent("useCursorFetch","true");
        // Streaming must not inject SET net_write_timeout into a Doris session.
        if (dorisFE) props.setProperty("netTimeoutForStreamingResults","0");
        if (!flight && hasCatalogParent())
            props.putIfAbsent("rewriteBatchedStatements","true");
        DriverManager.setLoginTimeout(30);
        // Instantiate exactly the class the Agent resolved, even when multiple
        // classpath services implement the same JDBC URL scheme.
        Driver driver = Class.forName(className).asSubclass(Driver.class).getDeclaredConstructor().newInstance();
        if (irisTLS) Iris.requireSecureDriver(driver);
        conn = driver.connect(url,props);
        if (conn == null) throw new SQLException("所选 JDBC 驱动不支持此连接地址");
        // A, B and PG databases can coexist on one Gauss server. Never
        // change the database's sql_mode just to generate identifiers.
        if (engine.equals("opengauss") || engine.equals("gaussdb")) {
            compatibility = optional(() -> {
                try (Statement s = conn.createStatement(); ResultSet rs = s.executeQuery("SHOW sql_compatibility")) {
                    return rs.next() ? rs.getString(1).strip().toUpperCase(Locale.ROOT) : "";
                }
            },"");
        }
        identifiers = new IdentifierDialect(namespace,compatibility.equals("B") ? '`' : quote.charAt(0),engine.equals("hive"));
        if (flight && !database.isEmpty()) {
            try (Statement stmt = conn.createStatement()) { stmt.execute("USE " + quote(database)); }
        }
        if (readOnly) {
            if (sqlite) {
                try (Statement stmt = conn.createStatement()) { stmt.execute("PRAGMA query_only=ON"); }
            } else if (engine.equals("postgresql") || engine.equals("dm") || engine.equals("yashandb")) {
                conn.setReadOnly(true);
                if (engine.equals("dm") && !conn.isReadOnly())
                    throw new SQLException("达梦驱动未启用只读模式，请检查连接兼容设置","25006");
                if (engine.equals("yashandb") && !conn.isReadOnly())
                    throw new SQLException("崖山驱动未启用只读模式","25006");
            } else {
                optional(() -> { conn.setReadOnly(true); return true; },false);
            }
        }
        catalog = sqlite ? "main" : usesCatalog() ? database : "";
        schema = "";
        refreshContext();
        if (engine.equals("gbase") && catalog.isBlank()) catalog = database;
        Reply out = new Reply();
        out.product = optional(() -> conn.getMetaData().getDatabaseProductName(),engine);
        if (engine.equals("trino")) {
            // Trino connects lazily. Its validateConnection endpoint rejects
            // valid unauthenticated HTTP deployments. A real query exercises
            // authentication and gives us the coordinator's version.
            try (Statement s = conn.createStatement()) {
                s.setQueryTimeout(30);
                try (ResultSet rs = s.executeQuery("SELECT version()")) {
                    if (!rs.next()) throw new SQLException("Trino 未返回版本信息");
                    out.version = rs.getString(1);
                }
            }
        } else out.version = optional(() -> conn.getMetaData().getDatabaseProductVersion(),"");
        // These drivers may advertise the MySQL or PostgreSQL wire protocol
        // version instead of the database release that the user connected to.
        if (hasCatalogParent()) {
            out.product = engine.equals("doris") ? "Apache Doris" : "StarRocks";
            String build = optional(() -> {
                try (Statement stmt = conn.createStatement();
                     ResultSet rs = stmt.executeQuery("SHOW VARIABLES LIKE 'version_comment'")) {
                    return rs.next() ? rs.getString(2) : null;
                }
            },"");
            if (!build.isBlank()) out.version = build.replaceFirst("(?i)^doris version doris-", "");
            if (productID.equals("selectdb") && build.toLowerCase(Locale.ROOT).contains("selectdb"))
                out.product = "SelectDB";
        } else if (cockroach || highgo) {
            String build = optional(() -> {
                try (Statement stmt = conn.createStatement()) {
                    stmt.setQueryTimeout(10);
                    try (ResultSet rs = stmt.executeQuery("SELECT version()")) {
                        return rs.next() ? rs.getString(1) : "";
                    }
                }
            },"");
            if (highgo && build.startsWith("HighGo Database ")) {
                // HgdbJdbc may return the compatibility version (PostgreSQL
                // 12.7) instead of the actual server build in its metadata.
                out.product = "HighGo Database";
                out.version = build.substring("HighGo Database ".length());
            } else if (cockroach && build.startsWith("CockroachDB ")) {
                out.product = "CockroachDB";
                out.version = build.substring("CockroachDB ".length()).split(" \\(",2)[0];
            }
        } else if (engine.equals("tidb")) {
            out.product = "TiDB";
            String build = optional(() -> {
                try (Statement stmt = conn.createStatement(); ResultSet rs = stmt.executeQuery("SELECT VERSION()")) {
                    return rs.next() ? rs.getString(1) : null;
                }
            },out.version);
            out.version = build.replaceFirst("(?i)^.*?-TiDB-v?", "");
        } else if (engine.equals("dm")) {
            // The JDBC metadata only reports the generic 8.0.0.0. ID_CODE
            // is also available to ordinary users who cannot query V$VERSION.
            String build = optional(() -> {
                try (Statement stmt = conn.createStatement(); ResultSet rs = stmt.executeQuery("SELECT ID_CODE() FROM DUAL")) {
                    return rs.next() ? rs.getString(1) : null;
                }
            },"").strip().replaceFirst("^-+","");
            if (!build.isEmpty()) out.version = out.version.isEmpty() ? build : out.version + " (" + build + ")";
        } else if (engine.equals("opengauss") || engine.equals("gaussdb")) {
            boolean gaussDB = engine.equals("gaussdb");
            out.product = gaussDB ? "GaussDB" : "openGauss";
            String build = optional(() -> {
                try (Statement stmt = conn.createStatement(); ResultSet rs = stmt.executeQuery("SELECT version()")) {
                    return rs.next() ? rs.getString(1) : null;
                }
            },"");
            // The GaussDB JDBC metadata can report 9.2.4 for kernel 507.0.T1.
            String product = gaussDB ? "GaussDB\\s+Kernel" : "openGauss";
            Matcher version = Pattern.compile("(?i)" + product + "\\s+([^\\s)]+)").matcher(build);
            if (version.find()) out.version = version.group(1);
        }
        objectKinds = metadata.discover(this,candidates,out.version);
        out.currentNamespace = currentNamespace;
        out.objectKinds.addAll(objectKinds);
        if (engine.equals("generic") && schema.isEmpty())
            out.schemaSupported = MetadataAdapter.schemaSupported(optional(conn::getMetaData,null));
        String sessionSQL = switch (engine) {
            case "postgresql" -> "SELECT pg_backend_pid()";
            case "sqlserver" -> "SELECT @@SPID";
            case "mysql", "mariadb", "tidb" -> "SELECT CONNECTION_ID()";
            default -> "";
        };
        if (!sessionSQL.isEmpty()) out.serverId = optional(() -> {
            try (Statement s = conn.createStatement(); ResultSet r = s.executeQuery(sessionSQL)) {
                return r.next() ? r.getString(1) : "";
            }
        },"");
        return withContext(out);
    }

    // JSSE state is scoped to this connection's JVM. The directory and store
    // disappear when the worker exits, including forced termination. TLS mode
    // and hostname verification remain controlled by the Agent's JDBC URL.
    private void configureTrust(String pem, Properties props) throws Exception {
        byte[] bytes = pem.getBytes(StandardCharsets.US_ASCII);
        CertificateFactory factory = CertificateFactory.getInstance("X.509");
        var chain = factory.generateCertificates(new ByteArrayInputStream(bytes));
        if (chain.size() != 1) throw new CertificateException("请提供一份受信任的 X.509 证书");
        X509Certificate trusted = (X509Certificate)chain.iterator().next();
        trusted.checkValidity();
        String secret = UUID.randomUUID().toString();
        KeyStore store = KeyStore.getInstance("JKS");
        store.load(null, null);
        store.setCertificateEntry("database",trusted);
        Path file = Files.createTempFile("jdbc-trust-", ".jks");
        try (OutputStream out = Files.newOutputStream(file)) { store.store(out,secret.toCharArray()); }
        System.setProperty("javax.net.ssl.trustStore",file.toString());
        System.setProperty("javax.net.ssl.trustStoreType",store.getType());
        System.setProperty("javax.net.ssl.trustStorePassword",secret);
        if (isPg(engine) || engine.equals("clickhouse")) {
            Path root = Files.createTempFile("jdbc-root-", ".pem");
            Files.write(root,bytes);
            props.setProperty("sslrootcert",root.toString());
        }
    }

    // Some JDBC getters return the login user or a cached initial database
    // after USE / ALTER SESSION. Read active values from the server when
    // available, including the new user's default schema on SQL Server.
    private boolean readServerScope() throws SQLException {
        String sql = switch (engine) {
            case "sqlserver" -> "SELECT SCHEMA_NAME(), DB_NAME()";
            case "oracle" -> "SELECT SYS_CONTEXT('USERENV','CURRENT_SCHEMA') FROM SYS.DUAL";
            case "dm", "yashandb" -> "SELECT SYS_CONTEXT('USERENV','CURRENT_SCHEMA') FROM DUAL";
            case "db2" -> "VALUES CURRENT SCHEMA";
            default -> "";
        };
        if (sql.isEmpty()) return false;
        try (Statement stmt = conn.createStatement(); ResultSet row = stmt.executeQuery(sql)) {
            if (!row.next()) return false;
            String active = row.getString(1);
            if (engine.equals("sqlserver")) catalog = row.getString(2);
            schema = Objects.toString(active,"");
            return true;
        }
    }

    private void refreshContext() {
        if (sqlite) return;
        if (engine.equals("iotdb")) {
            // JDBC getCatalog() is the product name. The database on the
            // server may also have changed through a user-issued USE.
            catalog = optional(() -> {
                try (Statement s=conn.createStatement(); ResultSet rs=s.executeQuery("SHOW CURRENT_DATABASE")) {
                    return rs.next() ? Objects.toString(rs.getString(1),"") : "";
                }
            },catalog);
            return;
        }
        if (engine.equals("hive")) {
            // HiveServer2 returns a Hive database in JDBC's schema slot.
            catalog = optional(conn::getSchema,catalog);
            return;
        }
        catalog = optional(conn::getCatalog,catalog);
        if (!usesCatalog() && !optional(this::readServerScope,false))
            schema = optional(conn::getSchema,engine.equals("postgresql") ? "" : schema);
        // IRIS returns SQLUSER as the active schema, but SQLUser in getSchemas().
        if (engine.equals("iris") && schema.equalsIgnoreCase("SQLUser")) schema = "SQLUser";
        if (mysql || engine.equals("clickhouse")) {
            String sql = mysql ? "SELECT DATABASE()" : "SELECT currentDatabase()";
            catalog = optional(() -> {
                try (Statement s=conn.createStatement(); ResultSet rs=s.executeQuery(sql)) {
                    // A catalog switch can clear DATABASE(). Do not carry a
                    // same-named database from the previous catalog forward.
                    return rs.next() ? Objects.toString(rs.getString(1),"") : null;
                }
            },catalog);
        }
        // Keep JDBC's database in catalog. These engines have no independent
        // SQL schema, so that wire slot carries the parent data catalog.
        currentNamespace = metadata.currentNamespace(conn);
        if (hasCatalogParent()) schema = currentNamespace;
        if (!usesCatalog() && schema.isEmpty() && Set.of("db2","oracle","dm","gbase").contains(engine))
            schema = optional(() -> conn.getMetaData().getUserName(),schema);
    }

    private Reply withContext(Reply out) {
        if (!out.objectKinds.isEmpty()) {
            out.definitionKinds.addAll(out.objectKinds);
            out.definitionKinds.retainAll(metadata.definitionKinds());
        }
        out.catalog = catalog;
        out.schema = schema;
        return out;
    }

    private void refreshContext(Reply result) {
        String previous = currentNamespace;
        refreshContext();
        if (!previous.equals(currentNamespace)) {
            result.currentNamespace = currentNamespace;
            result.objectKinds.addAll(objectKinds);
        }
    }

    char identifierQuote() { return identifiers.open(); }

    String quote(String identifier) throws SQLException { return identifiers.quote(identifier); }

    String qualified(Request req) throws SQLException {
        return qualified(req.catalog,req.schema,req.table);
    }

    String qualified(String catalog, String schema, String table) throws SQLException {
        if (hasCatalogParent() && schema != null && !schema.isEmpty()) {
            if (catalog == null || catalog.isEmpty()) throw new SQLException("请先选择该 Catalog 下的数据库");
            return quote(schema) + "." + quote(catalog) + "." + quote(table);
        }
        return identifiers.qualified(catalog,schema,table);
    }

    Reply execute(Operation op, Request req) throws Exception {
        op.timeout = req.timeout;
        op.check();
        // A pool health check must never close a pending export or issue SQL
        // inside the user's transaction.
        if (req.action.equals("validate")) {
            try {
                if (conn.isClosed() || (!transaction && cursors.isEmpty() && !conn.isValid(req.timeout)))
                    throw new SQLException("数据库连接检测失败","08003");
            } catch (SQLFeatureNotSupportedException | UnsupportedOperationException | AbstractMethodError unsupported) {
                // Older drivers may not implement Connection.isValid.
            }
            return withContext(new Reply());
        }
        // Do not allow a later commit (including implicit DDL commits)
        // to publish a partial edit if rollback to its savepoint failed.
        if (rollbackRequired && !req.action.equals("rollback") && !req.action.equals("release"))
            throw new SQLException("保存点回滚失败，必须先回滚整个事务或断开连接","25P02");
        // A second command while a streamed result is open can abort a
        // CockroachDB transaction. Keep the cursor and transaction usable.
        if (cockroach && transaction && !cursors.isEmpty()) {
            switch (req.action) {
                case "fetch","release","commit","rollback" -> {}
                default -> throw new SQLException("请先读完或关闭当前结果集，再在同一 CockroachDB 事务中执行其他操作","24000");
            }
        }
        if (req.action.equals("scriptBatch")) {
            if (!cursors.isEmpty() || exportCursor != null) throw new SQLException("脚本会话不能包含活动结果集");
            return withContext(ScriptBatch.execute(this,op,req));
        }
        if (req.action.equals("instanceMonitor")) {
            if (transaction || !cursors.isEmpty() || exportCursor != null)
                throw new SQLException("该连接正在使用，已跳过诊断");
            return withContext(new InstanceMonitor(this,op).read(req.objectType));
        }
        if (req.action.equals("viewSources")) {
            if (transaction || exportCursor != null)
                throw new SQLException("当前连接存在未结束事务，已跳过视图依赖");
            return withContext(MySQLViewSources.read(new Metadata(this,op,req)));
        }
        // A cancelled controller may have missed the initial cursor ID.
        // Never let unrelated work enter the export's private transaction.
        if (exportCursor != null && !(exportCursor.equals(req.cursor)
                && (req.action.equals("fetch") || req.action.equals("release")))) finishExport();
        Reply out = switch (req.action) {
            case "beginSnapshot","beginRestore" -> beginBackupTransaction(req.action.equals("beginSnapshot"));
            case "begin","commit","rollback" -> changeTransaction(req.action);
            case "setScope" -> setScope(op,req);
            case "deleteRows","editRows" -> gridRows(op,req);
            case "fetch","release" -> fetch(op,req);
            case "query","pooledRead","batch","explain","export","browse" -> {
                boolean explain = req.action.equals("explain");
                boolean batch = req.action.equals("batch");
                boolean export = req.action.equals("export");
                boolean browse = req.action.equals("browse");
                boolean oracleQuery = engine.equals("oracle") && req.action.equals("query") && !readOnly;
                boolean autoCommit = oracleQuery && !transaction && conn.getAutoCommit();
                boolean pgOperators = cockroach && (export || browse || transaction) && !batch && !explain && req.params.length == 0;
                SqlText.Parsed parsed = SqlText.single(req.sql,engine,compatibility,readOnly || export || browse ||
                    req.action.equals("pooledRead"),explain,batch,autoCommit,pgOperators);
                String sql = parsed.sql();
                if (oracleQuery && (parsed.verb().equals("SERVEROUTPUT") || parsed.verb().equals("COMMIT")))
                    yield oracleScript.command(conn,op,parsed);
                if (export && !parsed.verb().equals("SELECT"))
                    throw new SQLException("全量导出仅支持单条 SELECT 查询");
                if (batch) yield batch(op,req,sql);
                if (flight && req.params.length > 0)
                    throw new SQLException("Doris Flight SQL 不支持通用 JDBC 参数绑定，请使用面板导入或 FE 驱动");
                if (cursors.size() >= 8) throw new SQLException("最多保留 8 个结果集，请关闭其他结果后再执行");
                if (explain) yield explain(op,req,parsed);
                if (browse) yield firstPage(op,req.limit,engine.equals("postgresql")
                    ? new PostgresBrowse(this,req,parsed) : new TableBrowse(this,req,parsed));
                if (export && !transaction && engine.equals("postgresql")) yield streamExport(op,req,sql);
                Reply result = query(op,req,sql,parsed.verb());
                if (oracleQuery && result.columns.isEmpty()) oracleScript.readOutput(conn,op,result);
                // Do not issue a second SELECT after DML. It would invalidate
                // ROW_COUNT() and similar session-specific diagnostics.
                switch (parsed.verb()) {
                    case "USE","SET","RESET","ALTER","DISCARD","SWITCH" -> refreshContext(result);
                }
                if (transaction && (mysql || engine.equals("h2") || engine.equals("oracle") || engine.equals("dm") || engine.equals("yashandb"))) {
                    switch (parsed.verb()) {
                        case "CREATE","ALTER","DROP","TRUNCATE","RENAME","GRANT","REVOKE" ->
                            result.message = engine.equals("dm")
                                ? "达梦执行 DDL 前会隐式提交此前的操作。DDL 本身能否回滚取决于 DDL_AUTO_COMMIT 等设置"
                                : "此类语句可能导致数据库隐式提交，事务标志仅表示 JDBC 自动提交已关闭";
                    }
                }
                yield result;
            }
            default -> new Metadata(this,op,req).execute();
        };
        return withContext(out);
    }

    // Available on read-only connections too. Never pass caller-supplied SQL
    // through this path, or change the context of a pending transaction.
    private Reply setScope(Operation op, Request req) throws SQLException {
        if (transaction) throw new SQLException("请先提交或回滚事务，再切换数据库或模式","25001");
        if (sqlite) throw new SQLFeatureNotSupportedException("SQLite 不支持切换默认数据库");
        if (!req.sql.isEmpty() || req.params.length != 0 || req.batch.length != 0)
            throw new SQLException("切换数据库或模式时不能传入 SQL 或参数");
        boolean both = engine.equals("trino") || engine.equals("duckdb");
        boolean database = usesCatalog() || engine.equals("sqlserver");
        if ((!both && !database && !req.catalog.isEmpty()) ||
                (database && !hasCatalogParent() && !req.schema.isEmpty()))
            throw new SQLException("当前连接不支持切换这一层级");
        String name = database ? req.catalog : req.schema;
        String identifier = quote(name);
        if (isPg(engine)) {
            // SET search_path silently accepts missing and inaccessible
            // schemas. Only change it for an exact, usable namespace.
            String changed = new Metadata(this,op,req).scalar("""
                SELECT pg_catalog.set_config('search_path',pg_catalog.quote_ident(n.nspname),false)
                  FROM pg_catalog.pg_namespace n
                 WHERE n.nspname::text = ? AND n.nspname <> '$user'
                   AND pg_catalog.has_schema_privilege(n.oid,'USAGE')
                """,1,name);
            if (changed == null) throw new SQLException("模式不存在或没有访问权限","3F000");
        } else if (engine.equals("clickhouse")) {
            // The HTTP JDBC driver keeps the database in its request
            // settings. USE alone would only affect one HTTP request.
            if (new Metadata(this,op,req).scalar("SELECT name FROM system.databases WHERE name = ?",1,name) == null)
                throw new SQLException("数据库不存在或没有访问权限","3D000");
            conn.setSchema(name);
        } else {
            // A qualified USE changes both levels together. Switching the
            // parent first would strand the session if the child is invalid.
            if (identifierQuote() == '`' && (name.contains("\\") || req.schema.contains("\\")))
                throw new SQLException("数据库或目录名称不支持反斜杠");
            String sql;
            if (hasCatalogParent() && !req.schema.isEmpty())
                sql = "USE " + quote(req.schema) + "." + identifier;
            else if (both) sql = "USE " + quote(req.catalog) + "." + identifier;
            else if (database) sql = "USE " + identifier;
            else sql = switch (engine) {
                case "oracle", "yashandb" -> "ALTER SESSION SET CURRENT_SCHEMA = " + identifier;
                case "h2","dm" -> "SET SCHEMA " + identifier;
                case "db2" -> "SET CURRENT SCHEMA = " + identifier;
                default -> null;
            };
            if (sql == null) conn.setSchema(name);
            else try (Statement stmt = conn.createStatement()) {
                op.watch(stmt);
                op.execute(() -> stmt.execute(sql));
            }
        }
        Reply result = new Reply();
        refreshContext(result);
        // Some JDBC drivers silently ignore unsupported setters. Never keep
        // executing against an unverified target after a successful command.
        if ((!req.catalog.isEmpty() && !req.catalog.equals(catalog)) ||
                (!req.schema.isEmpty() && !req.schema.equals(schema)))
            throw new SQLException("无法确认切换后的数据库或模式，请重置连接后重试","08006");
        return result;
    }

    private Reply firstPage(Operation op, int limit, PageSource source) throws Exception {
        Reply page = source.page(op,limit);
        if (page.more) {
            page.cursor = UUID.randomUUID().toString();
            cursors.put(page.cursor,source);
        }
        return page;
    }

    private Reply fetch(Operation op, Request req) throws Exception {
        PageSource current = cursors.remove(req.cursor);
        if (current == null && req.action.equals("release")) return new Reply();
        if (current == null) throw new SQLException("结果集已释放，请重新执行查询");
        boolean discard = false;
        try {
            if (req.action.equals("release")) return new Reply();
            Reply page = current.page(op,req.limit);
            if (page.more) {
                page.cursor = req.cursor;
                cursors.put(page.cursor,current);
            }
            return page;
        } catch (Exception failure) {
            discard = dorisFE && (op.cancelled() || AgentJdbc.unsafeDorisResponse(failure));
            throw failure;
        } finally {
            if (!discard && !cursors.containsKey(req.cursor)) current.close();
            if (req.cursor.equals(exportCursor) && !cursors.containsKey(req.cursor)) finishExport();
        }
    }

    // pgJDBC fetches the full response in auto-commit. Open a short-lived
    // read-only transaction for a full export, without changing an existing
    // user transaction or releasing other (already buffered) editor results.
    private Reply streamExport(Operation op, Request req, String sql) throws Exception {
        beginPrivateRead(op);
        try {
            Reply page = query(op,req,sql,"SELECT");
            exportCursor = page.cursor;
            return page;
        } finally {
            if (exportCursor == null) finishExport();
        }
    }

    private void finishExport() throws SQLException {
        if (exportCursor != null) {
            PageSource cursor = cursors.remove(exportCursor);
            if (cursor != null) cursor.close();
            exportCursor = null;
        }
        endPrivateRead();
    }

    void beginPrivateRead(Operation op) throws SQLException {
        if (transaction || !conn.getAutoCommit()) throw new SQLException("已有活动事务，请使用普通查询");
        conn.setAutoCommit(false);
        try (Statement control = conn.createStatement()) {
            op.watch(control);
            control.execute("SET TRANSACTION READ ONLY");
        } catch (SQLException | RuntimeException failed) {
            endPrivateRead();
            throw failed;
        }
    }

    void endPrivateRead() throws SQLException {
        try {
            // A fatal pgJDBC buffer/transport error may already have closed
            // the socket. Preserve the original diagnostic, not "closed".
            if (conn.isClosed()) return;
            conn.rollback();
            conn.setAutoCommit(true);
        } catch (SQLException failed) {
            // Resuming automatic commits after a failed rollback is unsafe.
            try { conn.close(); } catch (SQLException close) { failed.addSuppressed(close); }
            throw failed;
        }
    }

    // A positive fetch size leaves Connector/J buffering the entire Doris
    // response. Its forward-only text stream requires Integer.MIN_VALUE.
    static void fetchSize(Statement stmt, int hint, boolean stream) throws SQLException {
        if (stream) stmt.setFetchSize(Integer.MIN_VALUE);
        else {
            try { stmt.setFetchSize(hint); }
            catch (SQLException | UnsupportedOperationException ignored) {}
        }
    }

    private Reply query(Operation op, Request req, String sql, String verb) throws Exception {
        boolean dmPlan = verb.equals("EXPLAIN") && engine.equals("dm");
        boolean stream = dorisFE && (verb.equals("SELECT") || verb.equals("WITH") || verb.equals("SHOW"));
        if (dmPlan && req.params.length > 0)
            throw new SQLException("达梦 EXPLAIN 不支持 JDBC 参数，请在编辑器中填写查询常量","0A000");
        // Keep extended protocol fetches for ordinary openGauss transaction
        // reads. Do not treat a native JSON ? operator as a bind marker.
        boolean cursorRead = transaction && engine.equals("opengauss") && !sql.contains("?")
            && !(sql.indexOf(96)>=0 && sql.contains(";"))
            && (sql.regionMatches(true,0,"SELECT",0,6) || sql.regionMatches(true,0,"WITH",0,4));
        boolean describeFirst = cockroach && (transaction || req.action.equals("export")) && SqlText.returnsRows(verb);
        boolean bind = req.params.length != 0 || cursorRead || describeFirst;
        Statement stmt = bind ? conn.prepareStatement(sql) : conn.createStatement();
        boolean held = false;
        try {
            op.watch(stmt);
            int fetchRows = engine.equals("postgresql") ? Postgres.FETCH_ROWS : 128;
            fetchSize(stmt,Math.min(fetchRows,req.limit),stream);
            if (bind) SqlText.bind((PreparedStatement)stmt,req.params,req.types,engine);
            Cursor.Description fields = describeFirst
                ? op.execute(() -> Cursor.describeCockroach((PreparedStatement)stmt)) : null;
            op.check();
            boolean rows = op.execute(() -> bind ? ((PreparedStatement)stmt).execute() : stmt.execute(sql));
            if (!rows) {
                if (dmPlan) return firstPage(op,req.limit,new DamengPlan(stmt));
                Reply out = new Reply();
                // Oracle consumes its update count on the first read. An
                // eagerly evaluated fallback would turn successful DML into 0.
                try { out.affected = Math.max(0,stmt.getLargeUpdateCount()); }
                catch (SQLException | UnsupportedOperationException | AbstractMethodError unsupported) {
                    out.affected = Math.max(0,stmt.getUpdateCount());
                }
                if (engine.equals("oracle")) {
                    SQLWarning warning = stmt.getWarnings();
                    if (warning != null) OracleScript.compilation(this,op,req,sql,warning,out);
                }
                return out;
            }
            Cursor cursor = new Cursor(stmt,stmt.getResultSet(),this,stream,fields);
            Reply page = firstPage(op,req.limit,cursor);
            if (page.more) {
                held = true;
                if (isPg(engine) && !transaction && !req.action.equals("export"))
                    page.message = "自动提交时驱动可能缓存全部结果，大查询可按主键范围分批，或开启事务查询并在读取后及时结束事务";
            }
            return page;
        } catch (Exception failure) {
            // The worker exits on a broken or cancelled stream. Do not
            // drain an unbounded result while the caller waits for it.
            held = stream && (op.cancelled() || AgentJdbc.unsafeDorisResponse(failure));
            throw failure;
        } finally {
            if (!held) stmt.close();
        }
    }

    // Validate every group before executing any of them. The old deleteRows
    // request remains valid and shares the same transaction guarantees.
    private Reply gridRows(Operation op, Request req) throws SQLException {
        if (readOnly) throw new SQLException("当前连接为只读模式", "25006");
        boolean deleting = req.action.equals("deleteRows");
        String name = deleting ? "批量删除" : "网格变更";
        String target = qualified(req);
        List<GridEdit> edits;
        if (deleting) {
            String sql = SqlText.single(req.sql,engine,compatibility,false,false,true).sql();
            if (!sql.startsWith("DELETE FROM " + target + " WHERE ") || req.params.length != 0 ||
                    req.batch.length < 2 || req.types.length == 0)
                throw new SQLException("批量删除需要指定表和逐行校验参数");
            edits = List.of(new GridEdit(sql,req.types,req.batch));
        } else {
            if (req.expectTransaction != transaction)
                throw new SQLException("原事务状态已改变，请刷新后重新编辑","25000");
            if (req.edits.isEmpty()) throw new SQLException("未提供网格变更");
            for (GridEdit edit : req.edits) {
                String sql = SqlText.single(edit.sql(),engine,compatibility,false,false,true).sql();
                if (!sql.equals(edit.sql()) || edit.rows().length == 0 ||
                    !(sql.startsWith("INSERT INTO " + target + " ") || edit.types().length > 0 &&
                        (sql.startsWith("UPDATE " + target + " SET ") && sql.contains(" WHERE ") ||
                         sql.startsWith("DELETE FROM " + target + " WHERE "))))
                    throw new SQLException("网格变更的语句或目标表不正确");
            }
            edits = req.edits;
        }
        for (GridEdit edit : edits)
            for (String[] row : edit.rows()) if (row.length != edit.types().length)
                throw new SQLException(name + "参数与表结构不匹配");
        if (NO_JDBC_TX.contains(engine) || !optional(() -> conn.getMetaData().supportsTransactions(),false))
            throw new SQLException("此连接不支持事务，无法执行" + name,"0A000");
        if (conn.getAutoCommit() == transaction) throw new SQLException("连接事务状态已改变，请刷新后重试");
        // A MySQL server can expose transactional and non-transactional
        // tables through the same JDBC connection.
        if (engine.equals("mysql") || engine.equals("mariadb")) {
            String transactional = new Metadata(this,op,req).scalar(
                "SELECT CASE WHEN COUNT(*)=1 THEN MAX(e.TRANSACTIONS) END FROM information_schema.TABLES t " +
                "JOIN information_schema.ENGINES e ON t.ENGINE=e.ENGINE " +
                "WHERE t.TABLE_SCHEMA=COALESCE(NULLIF(?,''),DATABASE()) AND t.TABLE_NAME=?",1,req.catalog,req.table);
            if (!"YES".equalsIgnoreCase(transactional))
                throw new SQLException("无法确认该表支持事务，未执行" + name,"0A000");
        }
        Savepoint mark = null;
        if (transaction) {
            if (!optional(() -> conn.getMetaData().supportsSavepoints(),false))
                throw new SQLException("当前事务不支持保存点。请先处理已有事务，再执行" + name,"0A000");
            mark = conn.setSavepoint();
            if (mark == null) throw new SQLException("无法创建保存点，未执行" + name,"0A000");
        } else {
            conn.setAutoCommit(false);
        }
        Reply result = new Reply();
        boolean committing = false, reset = false;
        try {
            if (conn.getAutoCommit()) throw new SQLException("驱动未关闭自动提交，未执行" + name,"0A000");
            // JDBC executeBatch may return SUCCESS_NO_INFO. Reuse the
            // prepared statement, checking each count before committing.
            for (GridEdit edit : edits) {
                op.check();
                try (PreparedStatement stmt = conn.prepareStatement(edit.sql())) {
                    op.watch(stmt);
                    for (String[] row : edit.rows()) {
                        op.check();
                        SqlText.bind(stmt,row,edit.types(),engine);
                        int count = op.execute(stmt::executeUpdate);
                        if (count != 1) throw new SQLException(count == 0 ?
                            "未匹配原始数据，记录可能已被更新或删除，请刷新后核对" : "影响行数异常，请刷新后核对","40001");
                        result.affected++;
                    }
                } catch (SQLException failed) {
                    throw new SQLException("第 " + (result.affected+1) + " 条变更失败，" + failed.getMessage(),
                        failed.getSQLState(),failed.getErrorCode(),failed);
                }
            }
            op.check();
            if (!transaction) {
                committing = true;
                conn.commit();
                reset = true;
            }
        } catch (SQLException | RuntimeException | LinkageError failed) {
            try {
                if (transaction) conn.rollback(mark);
                else conn.rollback();
                reset = true;
            } catch (SQLException | RuntimeException | LinkageError rollback) {
                // Re-enabling auto-commit could commit a partial edit.
                rollbackRequired = true;
                if (!transaction) conn.close();
                else throw new SQLException(name + "回滚到保存点失败，请回滚整个事务或断开连接。" + failed.getMessage(),
                    "25P02",failed);
                throw new SQLException(name + "回滚失败，请核对数据和事务状态。" + failed.getMessage(),
                    rollback instanceof SQLException e ? e.getSQLState() : null,failed);
            }
            SQLException cause = failed instanceof SQLException e ? e : new SQLException(failed);
            String detail = committing ? name + "提交状态未知，请刷新核对。" : "已回滚本次" + (deleting ? "删除" : "变更") + "。";
            throw new SQLException(detail + failed.getMessage(),cause.getSQLState(),cause.getErrorCode(),failed);
        } finally {
            if (transaction) {
                try { conn.releaseSavepoint(mark); }
                catch (SQLException | UnsupportedOperationException | AbstractMethodError ignored) { /* Optional in JDBC. */ }
            } else if (reset) {
                try { conn.setAutoCommit(true); }
                catch (SQLException failed) {
                    conn.close();
                    throw new SQLException(name + "后连接状态异常，请重新连接并核对数据","08003",failed);
                }
            }
        }
        return result;
    }

    private Reply batch(Operation op, Request req, String sql) throws Exception {
        if (readOnly) throw new SQLException("当前连接为只读模式", "25006");
        if (req.batch.length == 0 || req.batch[0].length == 0)
            throw new SQLException("请提供批处理参数");
        for (String[] row : req.batch) {
            if (row.length != req.batch[0].length) throw new SQLException("批处理每行参数数量必须相同");
        }
        if (flight || engine.equals("hive")) {
            String insert = FlightInsert.build(sql,req,!flight);
            try (Statement stmt = conn.createStatement()) {
                op.watch(stmt);
                op.execute(() -> stmt.execute(insert));
                Reply out = new Reply();
                out.affected = Math.max(0,optional(stmt::getUpdateCount,-1));
                if (out.affected == 0) out.message = (flight ? "Doris Flight SQL" : "HiveServer2")
                    + " 未提供影响行数，请刷新数据核对";
                return out;
            }
        }
        boolean atomic = !transaction && !NO_JDBC_TX.contains(engine)
            && optional(() -> conn.getMetaData().supportsTransactions(),false);
        if (atomic) changeTransaction("begin");
        Reply result = new Reply();
        try {
            try (PreparedStatement stmt = conn.prepareStatement(sql)) {
                op.watch(stmt);
                for (String[] values : req.batch) {
                    op.check();
                    SqlText.bind(stmt,values,req.types,engine);
                    stmt.addBatch();
                }
                op.check();
                for (int count : op.execute(stmt::executeBatch)) {
                    if (count == Statement.EXECUTE_FAILED) throw new SQLException("批处理存在失败的记录");
                    if (count == Statement.SUCCESS_NO_INFO) result.message = "驱动未提供完整的影响行数";
                    else result.affected += count;
                }
            }
            op.check();
        } catch (Exception err) {
            if (atomic) changeTransaction("rollback");
            else if (!transaction || err instanceof BatchUpdateException) {
                String note = transaction ? "请检查事务并回滚失败的批次" : "此驱动无法保证原子批处理，可能已部分写入";
                SQLException sqlErr = err instanceof SQLException e ? e : new SQLException(err);
                throw new SQLException(note + "：" + sqlErr.getMessage(),sqlErr.getSQLState(),sqlErr.getErrorCode());
            }
            throw err;
        }
        if (atomic) changeTransaction("commit");
        else if (!transaction) result.message = "驱动未保证事务回滚，批次按驱动默认方式执行，请核对写入结果";
        return result;
    }

    // Snapshot readers and InnoDB locking reads need REPEATABLE READ. A
    // PostgreSQL restore re-reads each table after taking ACCESS EXCLUSIVE.
    // It must see rows committed since preflight, even after earlier queries.
    private Reply beginBackupTransaction(boolean snapshot) throws SQLException {
        if (!(engine.equals("mysql") || engine.equals("postgresql")) || transaction || !conn.getAutoCommit())
            throw new SQLException("备份或恢复需要独立的 MySQL 或 PostgreSQL 连接","0A000");
        if (snapshot != readOnly || conn.isReadOnly() != snapshot)
            throw new SQLException("备份或恢复的连接只读状态不符","25006");
        int level = !snapshot && engine.equals("postgresql")
            ? Connection.TRANSACTION_READ_COMMITTED : Connection.TRANSACTION_REPEATABLE_READ;
        conn.setTransactionIsolation(level);
        if (conn.getTransactionIsolation() != level)
            throw new SQLException("事务隔离级别不符，已停止备份或恢复","0A000");
        return changeTransaction("begin");
    }

    private Reply changeTransaction(String action) throws SQLException {
        if (action.equals("begin")) {
            if (transaction) throw new SQLException("已有未提交的事务");
            if (NO_JDBC_TX.contains(engine) || !optional(() -> conn.getMetaData().supportsTransactions(),true))
                throw new SQLException("当前引擎的 JDBC 连接无法保证事务回滚，面板不提供事务控制");
            releaseAll();
            conn.setAutoCommit(false);
            transaction = true;
        } else {
            if (!transaction) throw new SQLException("当前没有活动事务");
            releaseAll();
            if (action.equals("commit")) conn.commit();
            else conn.rollback();
            conn.setAutoCommit(true);
            transaction = false;
            rollbackRequired = false;
            if (isPg(engine)) refreshContext();
        }
        return new Reply();
    }

    private Reply explain(Operation op, Request req, SqlText.Parsed parsed) throws Exception {
        String sql = parsed.sql();
        if (req.explainJSON) {
            if (engine.equals("postgresql") && !cockroach)
                return query(op,req,"EXPLAIN (FORMAT JSON) " + sql,"EXPLAIN");
            if (engine.equals("mysql"))
                return query(op,req,"EXPLAIN FORMAT=JSON " + sql,"EXPLAIN");
            throw new SQLException("当前连接不支持 JSON 计划，请选择普通计划");
        }
        switch (engine) {
            case "sqlite": return query(op,req,"EXPLAIN QUERY PLAN " + sql,"EXPLAIN");
            case "sqlserver": return EnterprisePlan.sqlServer(this,op,req,parsed);
            case "oracle", "db2": return EnterprisePlan.explain(this,op,req,sql);
            default: return query(op,req,"EXPLAIN " + sql,"EXPLAIN");
        }
    }

    private void releaseAll() {
        for (PageSource c : cursors.values()) {
            try { c.close(); } catch (SQLException ignored) {}
        }
        cursors.clear();
    }

    void close() {
        releaseAll();
        if (conn != null) {
            if (transaction || rollbackRequired || exportCursor != null) try { conn.rollback(); } catch (SQLException ignored) {}
            try { conn.close(); } catch (SQLException ignored) {}
        }
        password = null;
    }
}
