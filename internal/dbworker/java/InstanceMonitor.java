import java.sql.*;
import java.util.*;
import java.util.regex.Pattern;

// Read-only presets. Never pass renderer SQL, server-provided SQL text,
// identifiers or UI filters back to the database. No persistent cursors.
final class InstanceMonitor {
    private final DbSession db;
    private final Operation op;
    private static final int LIMIT = 100;
    private static final String SQL = "语句摘要";
    private static final String VISIBLE = "仅显示当前账号可见的会话。";
    private static final String LIVE = "历史统计不可用，改为显示当前执行至少 1 秒的查询。";
    private static final String STATE = "仅匹配可见会话的锁等待状态，不能据此排除其他阻塞。";
    // SET can assign a bare identifier. Mask the statement before the
    // literal scanner, including vendor-specific credential settings.
    private static final Pattern SENSITIVE = Pattern.compile(
        "(?iu)password|passwd|pwd|passphrase|secret|token|credential|identified|authorization|"
        + "(?:access|private|api)[_ -]?key|bearer\\s|basic\\s|jdbc:|://|密码|口令|令牌|密钥");

    InstanceMonitor(DbSession db, Operation op) { this.db = db; this.op = op; }

    Reply read(String kind) throws SQLException {
        if (db.cockroach) throw new SQLException("当前产品不支持该诊断");
        return switch(kind) {
            case "summary" -> summary();
            case "sessions" -> sessions(false);
            case "slow" -> optional(this::slow, () -> sessions(true));
            case "locks" -> optional(this::locks, () -> {
                if (db.engine.equals("postgresql")) return pgLocks(false);
                if (db.mysql) return processList("locks");
                throw new SQLException("当前账号无法读取锁统计，请检查 system.metrics 的访问权限");
            });
            default -> throw new SQLException("不支持的诊断类型");
        };
    }

    private Reply optional(DbSession.Lookup<Reply> primary, DbSession.Lookup<Reply> fallback) throws SQLException {
        try { return primary.get(); }
        catch (SQLException e) {
            op.check();
            String state = Objects.toString(e.getSQLState(),"");
            if (state.startsWith("08") || state.equals("57014") || state.startsWith("HYT") ||
                    e instanceof SQLTimeoutException || e instanceof SQLRecoverableException) throw e;
            return fallback.get();
        }
    }

    private Reply summary() throws SQLException {
        switch (db.engine) {
            case "mysql":
                return optional(() -> {
                    Map<String,String> m = new HashMap<>();
                    scan("SHOW GLOBAL STATUS WHERE Variable_name IN ('Threads_connected','Threads_running','Innodb_row_lock_current_waits','Queries','Slow_queries')",
                        rs -> m.put(rs.getString(1).toLowerCase(Locale.ROOT),rs.getString(2)));
                    if (!m.containsKey("threads_connected")) throw new SQLException("未读取到全局状态");
                    Reply out = result("全局线程数包含监控连接。慢查询累计使用服务器的慢查询阈值。",
                        "sessions","running","waiting","queries","slow");
                    out.rows.add(new String[]{m.get("threads_connected"),m.get("threads_running"),m.get("innodb_row_lock_current_waits"),
                        m.get("queries"),m.get("slow_queries")});
                    return out;
                }, () -> processList("summary"));
            case "postgresql":
                return select("""
                    SELECT count(*),count(*) FILTER (WHERE state='active'),
                           count(*) FILTER (WHERE wait_event_type='Lock'),
                           (SELECT sum(xact_commit+xact_rollback) FROM pg_catalog.pg_stat_database),
                           (SELECT sum(deadlocks) FROM pg_catalog.pg_stat_database)
                    FROM pg_catalog.pg_stat_activity
                    WHERE pid<>pg_catalog.pg_backend_pid() AND backend_type='client backend'
                    """, VISIBLE+"事务与死锁累计来自所有数据库。","sessions","running","waiting","transactions","deadlocks");
            case "clickhouse":
                return select("""
                    SELECT sumIf(value,metric IN ('TCPConnection','HTTPConnection')),sumIf(value,metric='Query'),
                           sumIf(value,metric IN ('RWLockWaitingReaders','RWLockWaitingWriters','ContextLockWait')),
                           sumIf(value,metric='MemoryTracking') FROM system.metrics
                    WHERE metric IN ('TCPConnection','HTTPConnection','Query','RWLockWaitingReaders',
                                     'RWLockWaitingWriters','ContextLockWait','MemoryTracking')
                    ""","当前节点的 TCP 与 HTTP 连接、执行查询、等待锁的线程和跟踪内存。","sessions","running","waiting","memory");
            case "doris", "starrocks": return processList("summary");
            default: throw new SQLException("此引擎暂不支持实例概览");
        }
    }

    private Reply sessions(boolean slow) throws SQLException {
        String note = (slow ? LIVE : "") + VISIBLE;
        switch (db.engine) {
            case "postgresql":
                return select("""
                    SELECT pid,usename,datname,state,
                           CASE WHEN state='active' THEN round(extract(epoch FROM (now()-query_start))::numeric,2) END,
                           wait_event_type,wait_event,CASE WHEN state='active' THEN left(query,512) END
                    FROM pg_catalog.pg_stat_activity
                    WHERE pid<>pg_catalog.pg_backend_pid() AND backend_type='client backend'
                    """ + (slow ? " AND state='active' AND query_start <= now()-interval '1 second'" : "") +
                    " ORDER BY (state='active') DESC NULLS LAST,query_start NULLS LAST LIMIT 101",
                    note,"进程","用户","数据库","状态","执行秒数","等待类型","等待事件",SQL);
            case "mysql":
                return optional(() -> select("""
                    SELECT ID,USER,DB,COMMAND,TIME,STATE,LEFT(INFO,512)
                    FROM performance_schema.processlist WHERE ID<>CONNECTION_ID()
                    """ + (slow ? " AND COMMAND<>'Sleep' AND TIME>=1" : "") +
                    " ORDER BY (COMMAND='Sleep'),TIME DESC LIMIT 101",
                    note,"连接","用户","数据库","命令","状态秒数","状态",SQL), () -> processList(slow ? "slow" : "sessions"));
            case "doris", "starrocks": return processList(slow ? "slow" : "sessions");
            case "clickhouse":
                return select("""
                    SELECT query_id,user,round(elapsed,2),read_rows,read_bytes,memory_usage,substring(query,1,512)
                    FROM system.processes WHERE query_id<>currentQueryID()
                    """ + (slow ? " AND elapsed>=1" : "") + " ORDER BY elapsed DESC LIMIT 101",
                    note+"当前节点的运行中查询，不含空闲连接。","查询 ID","用户","执行秒数","读取行","读取字节","内存字节",SQL);
            default: throw new SQLException("此引擎暂不支持会话诊断");
        }
    }

    private Reply slow() throws SQLException {
        // History tables are optional. Never enable logging or install an
        // extension. Limit audit/log reads to recent partitions and one hour.
        return switch (db.engine) {
            case "mysql" -> select("""
                SELECT SCHEMA_NAME,COUNT_STAR,ROUND(AVG_TIMER_WAIT/1000000000,2),ROUND(MAX_TIMER_WAIT/1000000000,2),
                       SUM_ROWS_EXAMINED,LEFT(DIGEST_TEXT,512)
                FROM performance_schema.events_statements_summary_by_digest
                WHERE DIGEST_TEXT IS NOT NULL AND MAX_TIMER_WAIT>=1000000000000
                ORDER BY AVG_TIMER_WAIT DESC LIMIT 101
                ""","Performance Schema 累计摘要，最长耗时至少 1 秒，按平均耗时排序。",
                "数据库","次数","平均毫秒","最长毫秒","扫描行",SQL);
            case "postgresql" -> select("""
                SELECT d.datname,s.calls,round(s.mean_exec_time::numeric,2),round(s.max_exec_time::numeric,2),
                       s.rows,left(s.query,512)
                FROM public.pg_stat_statements s LEFT JOIN pg_catalog.pg_database d ON d.oid=s.dbid
                WHERE s.max_exec_time>=1000 ORDER BY s.mean_exec_time DESC LIMIT 101
                ""","public.pg_stat_statements 累计摘要，最长执行至少 1 秒，按平均耗时排序。",
                "数据库","次数","平均毫秒","最长毫秒","结果行",SQL);
            case "doris" -> select("""
                SELECT `time`,query_id,`user`,db,query_time,LEFT(stmt,512)
                FROM __internal_schema.audit_log
                WHERE `time`>=DATE_SUB(NOW(), INTERVAL 1 HOUR) AND query_time>=1000
                ORDER BY query_time DESC LIMIT 101
                ""","Doris 审计表中最近 1 小时耗时至少 1 秒的查询。","时间","查询 ID","用户","数据库","耗时毫秒",SQL);
            case "starrocks" -> select("""
                SELECT `timestamp`,queryId,`user`,db,queryTime,LEFT(stmt,512)
                FROM starrocks_audit_db__.starrocks_audit_tbl__
                WHERE `timestamp`>=DATE_SUB(NOW(), INTERVAL 1 HOUR) AND queryTime>=1000
                ORDER BY queryTime DESC LIMIT 101
                ""","StarRocks 默认审计表中最近 1 小时耗时至少 1 秒的查询。","时间","查询 ID","用户","数据库","耗时毫秒",SQL);
            case "clickhouse" -> select("""
                SELECT event_time,query_id,user,query_duration_ms,read_rows,read_bytes,substring(query,1,512)
                FROM system.query_log WHERE event_date>=yesterday() AND event_time>=now()-INTERVAL 1 HOUR
                   AND type='QueryFinish' AND is_initial_query=1 AND query_duration_ms>=1000
                ORDER BY query_duration_ms DESC LIMIT 101
                SETTINGS max_execution_time=4,max_rows_to_read=200000,max_bytes_to_read=33554432
                ""","当前节点最近 1 小时已完成且耗时至少 1 秒的初始查询，日志可能有延迟。",
                "时间","查询 ID","用户","耗时毫秒","读取行","读取字节",SQL);
            default -> throw new SQLException("此引擎暂不支持慢查询统计");
        };
    }

    private Reply pgLocks(boolean blocking) throws SQLException {
        return select("""
            SELECT pid,usename,datname,wait_event,
            """ + (blocking ? "pg_catalog.pg_blocking_pids(pid)::text," : "NULL,") + """
                   round(extract(epoch FROM now()-query_start)::numeric,2),left(query,512)
            FROM pg_catalog.pg_stat_activity
            WHERE wait_event_type='Lock' AND pid<>pg_catalog.pg_backend_pid()
            ORDER BY query_start LIMIT 101
            """,blocking ? "阻塞进程可能有多个，执行秒数包含等待前的运行时间。" : "无法读取阻塞进程，仅列出正在等待锁的会话。",
            "等待进程","用户","数据库","等待事件","阻塞进程","执行秒数",SQL);
    }

    private Reply locks() throws SQLException {
        return switch (db.engine) {
            case "mysql" -> select("""
                SELECT waiting_pid,blocking_pid,wait_age_secs,locked_table,locked_index,waiting_lock_mode,blocking_lock_mode
                FROM sys.innodb_lock_waits ORDER BY wait_age_secs DESC LIMIT 101
                ""","InnoDB 事务锁的等待和阻塞连接。","等待连接","阻塞连接","等待秒数","锁定表","索引","等待模式","持有模式");
            case "postgresql" -> pgLocks(true);
            case "starrocks" -> select("""
                SELECT lock_type,lock_object,lock_mode,hold_time_ms,thread_info,waiter_list
                FROM sys.fe_locks WHERE granted=false OR (waiter_list IS NOT NULL AND waiter_list NOT IN ('','[]'))
                ORDER BY hold_time_ms DESC LIMIT 101
                ""","当前 FE 的元数据锁，持有时间与等待时间不同。","锁类型","对象","锁模式","持有毫秒","线程","等待线程");
            case "doris" -> processList("locks");
            case "clickhouse" -> select("""
                SELECT metric,value FROM system.metrics
                WHERE metric IN ('RWLockWaitingReaders','RWLockWaitingWriters','ContextLockWait')
                ORDER BY metric LIMIT 101
                ""","当前节点等待读锁、写锁及全局上下文锁的线程数，未提供逐会话阻塞链。","锁指标","等待线程数");
            default -> throw new SQLException("此引擎暂不支持锁统计");
        };
    }

    private Reply processList(String kind) throws SQLException {
        boolean summary = kind.equals("summary"), slow = kind.equals("slow"), locks = kind.equals("locks");
        String note = (slow ? LIVE : locks ? STATE : "") + VISIBLE;
        Reply out = summary
            ? result(note+"等待数按可见会话状态匹配。","sessions","running","waiting","pending")
            : result(note,"连接","用户","数据库","命令","状态秒数","状态","排队",SQL);
        int[] counts = new int[4];
        Map<String,Integer> fields = new HashMap<>();
        out.truncated = scan("SHOW PROCESSLIST", rs -> {
            if (fields.isEmpty()) {
                ResultSetMetaData md = rs.getMetaData();
                for (int i=1; i<=md.getColumnCount(); i++)
                    fields.put(md.getColumnLabel(i).toLowerCase(Locale.ROOT),i);
                if (!fields.containsKey("command") || !fields.containsKey("id"))
                    throw new SQLException("当前版本的会话列表字段不可用");
            }
            String command = field(rs,fields,"command"), state = field(rs,fields,"state");
            String text = field(rs,fields,"info");
            if ("Yes".equalsIgnoreCase(field(rs,fields,"currentconnected")) ||
                    "SHOW PROCESSLIST".equalsIgnoreCase(Objects.toString(text,"").trim())) return;
            String status = Objects.toString(state,"").toLowerCase(Locale.ROOT);
            boolean waiting = status.equals("locked") || (status.contains("wait") && status.contains("lock"));
            boolean active = command!=null && !command.equalsIgnoreCase("Sleep") && !command.equalsIgnoreCase("Daemon");
            String queued = field(rs,fields,"ispending");
            if (summary) {
                counts[0]++;
                if (active) counts[1]++;
                if (waiting) counts[2]++;
                if ("true".equalsIgnoreCase(queued) || "1".equals(queued)) counts[3]++;
                return;
            }
            String seconds = field(rs,fields,"time");
            if (locks && !waiting) return;
            if (slow) {
                try { if (!active || Double.parseDouble(Objects.toString(seconds,"0")) < 1) return; }
                catch (NumberFormatException unsupported) { return; }
            }
            out.rows.add(new String[]{field(rs,fields,"id"),field(rs,fields,"user"),field(rs,fields,"db"),
                command,seconds,state,queued,preview(text)});
        });
        if (summary) out.rows.add(new String[]{String.valueOf(counts[0]),String.valueOf(counts[1]),
            fields.containsKey("state") ? String.valueOf(counts[2]) : null,
            fields.containsKey("ispending") ? String.valueOf(counts[3]) : null});
        return out;
    }

    private static String field(ResultSet rs, Map<String,Integer> fields, String key) throws SQLException {
        Integer i = fields.get(key);
        return i==null ? null : bounded(rs.getString(i));
    }

    private static Reply result(String note, String... names) {
        Reply out = new Reply();
        out.message = note;
        for (String name : names) {
            Column col = new Column();
            col.name = name;
            col.type = "VARCHAR";
            col.jdbcType = Types.VARCHAR;
            col.nullable = true;
            out.columns.add(col);
        }
        return out;
    }

    private Reply select(String sql, String note, String... names) throws SQLException {
        Reply out = result(note,names);
        out.truncated = scan(sql,rs -> {
            String[] row = new String[names.length];
            for (int i=0; i<row.length; i++) {
                String value = rs.getString(i+1);
                row[i] = names[i].equals(SQL) ? preview(value) : bounded(value);
            }
            out.rows.add(row);
        });
        return out;
    }

    @FunctionalInterface interface Row { void read(ResultSet rs) throws SQLException; }

    private boolean scan(String sql, Row fn) throws SQLException {
        try (Statement stmt = db.conn.createStatement()) {
            op.watch(stmt);
            try { stmt.setMaxRows(LIMIT+1); }
            catch (SQLException | UnsupportedOperationException | AbstractMethodError unsupported) { op.check(); }
            try (ResultSet rs = op.execute(() -> stmt.executeQuery(sql))) {
                int count = 0;
                while (rs.next()) {
                    op.check();
                    if (++count>LIMIT) return true;
                    fn.read(rs);
                }
            }
        }
        return false;
    }

    private static String bounded(String value) {
        if (value==null || value.length()<=256) return value;
        return value.substring(0,Character.isHighSurrogate(value.charAt(255)) ? 255 : 256)+"…";
    }

    // Never return literal strings, numeric literals, trailing comments or
    // credential statements. Mask the rest after ambiguous dialect syntax.
    static String preview(String raw) {
        if (raw==null || raw.isBlank()) return null;
        String sql = raw.substring(0,Math.min(raw.length(),512)).stripLeading();
        if (SENSITIVE.matcher(sql).find()) return "已隐藏敏感语句";
        StringBuilder text = new StringBuilder();
        int i=0;
        while (i<sql.length() && text.length()<220) {
            char ch=sql.charAt(i++);
            if (ch=='#' || ch=='$' || ch==';' || ch=='\\' || (i<sql.length() &&
                    (ch=='-' && sql.charAt(i)=='-' || ch=='/' && sql.charAt(i)=='*'))) {
                text.append('…');
                break;
            }
            if (ch=='\'' || ch=='"' || ch=='`') {
                text.append('?');
                while (i<sql.length()) {
                    char c = sql.charAt(i++);
                    if (c=='\\') return text.append('…').toString();
                    if (c==ch) {
                        if (i<sql.length() && sql.charAt(i)==ch) i++;
                        else break;
                    }
                }
            } else if (Character.isDigit(ch)) {
                text.append('?');
                while (i<sql.length() && (Character.isLetterOrDigit(sql.charAt(i)) || sql.charAt(i)=='.')) i++;
            } else if (Character.isWhitespace(ch)) {
                if (text.length()>0 && text.charAt(text.length()-1)!=' ') text.append(' ');
            } else text.append(ch);
        }
        return bounded(text.toString());
    }
}
