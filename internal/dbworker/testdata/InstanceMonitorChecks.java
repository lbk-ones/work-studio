import java.lang.reflect.*;
import java.sql.*;
import java.util.*;
import javax.sql.rowset.RowSetMetaDataImpl;

// Exercise a restricted account without requiring a database or driver JAR.
final class InstanceMonitorChecks {
    private static <T> T stub(Class<T> type, InvocationHandler handler) {
        return type.cast(Proxy.newProxyInstance(type.getClassLoader(),new Class<?>[]{type},handler));
    }

    public static void main(String[] args) throws Exception {
        for (String sql : List.of(
                "SELECT 'HIDDEN',42 FROM t", "UPDATE t SET remark='it''s HIDDEN'",
                "SELECT $$HIDDEN$$", "SELECT 1 /* HIDDEN */", "select `HIDDEN`",
                "select 1 -- HIDDEN", "SELECT 'a\\'HIDDEN'", "ALTER USER test IDENTIFIED BY HIDDEN",
                "SELECT 1; SELECT HIDDEN", "SELECT PASSWORD=HIDDEN", "SET app.api_key TO HIDDEN",
                "SET app.ApiKey = HIDDEN", "SET app.pwd TO HIDDEN", "SET app.passphrase TO HIDDEN",
                "SET app.密钥 TO HIDDEN", "SET app.令牌 TO HIDDEN")) {
            if (InstanceMonitor.preview(sql).contains("HIDDEN")) throw new AssertionError("literal leaked");
        }
        if (InstanceMonitor.preview(" ".repeat(40)) != null) throw new AssertionError("blank SQL");
        if (!InstanceMonitor.preview("SELECT name FROM orders WHERE id=123").equals("SELECT name FROM orders WHERE id=?"))
            throw new AssertionError("ordinary statements must remain useful");
        String[] labels = {"Id","User","Db","Command","Time","State","IsPending","Info"};
        RowSetMetaDataImpl fields = new RowSetMetaDataImpl();
        fields.setColumnCount(labels.length);
        for (int i=0; i<labels.length; i++) fields.setColumnLabel(i+1,labels[i]);
        int[] calls = {0};
        DbSession db = new DbSession();
        db.engine="mysql";
        db.mysql=true;
        db.conn = stub(Connection.class,(proxy,m,v) -> {
            if (!m.getName().equals("createStatement")) throw new AssertionError("not a simple statement");
            return stub(Statement.class,(stmt,method,params) -> switch(method.getName()) {
                case "close", "setQueryTimeout" -> null;
                case "setMaxRows" -> {
                    if (!Integer.valueOf(101).equals(params[0])) throw new AssertionError("unbounded read");
                    yield null;
                }
                case "executeQuery" -> {
                    calls[0]++;
                    String sql = (String)params[0];
                    if (!sql.startsWith("SHOW ") && !sql.startsWith("SELECT ")) throw new AssertionError("unexpected operation");
                    if (!sql.equals("SHOW PROCESSLIST")) throw new SQLException("forbidden","42501");
                    int[] pos={0};
                    yield stub(ResultSet.class,(rs,read,params2) -> switch(read.getName()) {
                        case "close" -> null;
                        case "next" -> {
                            if (++pos[0]>101) throw new AssertionError("read beyond the row limit");
                            yield true;
                        }
                        case "getMetaData" -> fields;
                        case "getString" -> switch((int)params2[0]) {
                            case 1 -> String.valueOf(pos[0]);
                            case 2 -> "u".repeat(300);
                            case 3 -> "db";
                            case 4 -> pos[0]%2==0 ? "Query" : "Sleep";
                            case 5 -> "3";
                            case 6 -> pos[0]%5==0 ? "Waiting for table metadata lock" : "";
                            case 7 -> "false";
                            case 8 -> "SELECT 'HIDDEN'";
                            default -> throw new AssertionError();
                        };
                        default -> throw new AssertionError(read.getName());
                    });
                }
                default -> throw new AssertionError(method.getName());
            });
        });
        InstanceMonitor monitor = new InstanceMonitor(db,new Operation(1));
        Reply summary=monitor.read("summary"),sessions=monitor.read("sessions"),locks=monitor.read("locks"),slow=monitor.read("slow");
        if (!Arrays.equals(summary.rows.get(0),new String[]{"100","50","20","0"}) ||
                sessions.rows.size()!=100 || !sessions.truncated || locks.rows.size()!=20 || slow.rows.size()!=50 ||
                calls[0]!=9 || !slow.message.contains("当前执行")) throw new AssertionError("incorrect fallback");
        for (Reply snapshot: List.of(summary,sessions,locks,slow)) {
            for (String[] row: snapshot.rows) for (String cell : row)
                if (cell!=null && (cell.contains("HIDDEN") || cell.length()>257)) throw new AssertionError("invalid text");
        }
        Operation cancelled=new Operation(2);
        cancelled.cancel();
        try {
            new InstanceMonitor(db,cancelled).read("slow");
            throw new AssertionError("cancelled diagnostic continued");
        } catch (SQLException expected) {
            if (!"57014".equals(expected.getSQLState()) || calls[0]!=9) throw new AssertionError("retried on cancellation");
        }
    }
}
