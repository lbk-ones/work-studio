import java.sql.*;

// A packet of individual DML statements amortizes the Agent round trip.
// JDBC executeBatch may continue after an error, so dispatch sequentially
// and return the exact number completed. Only the controller may commit.
final class ScriptBatch {
    // A script has no results grid. Drain a single read forward-only, without
    // buffering a full result in Connector/J or transferring any cell values.
    // In pgJDBC a positive fetch size is effective inside our transaction.
    private static void discard(DbSession db, Operation op, Statement stmt, String sql) throws SQLException {
        SqlText.Parsed parsed=SqlText.single(sql,db.engine,false,false,false);
        if (!parsed.verb().equals("SELECT")) throw new SQLException("脚本结果丢弃仅适用于 SELECT");
        stmt.setFetchSize(db.engine.equals("mysql") ? Integer.MIN_VALUE : 32);
        try (ResultSet rows=op.execute(() -> stmt.executeQuery(parsed.sql()))) {
            while (rows.next()) op.check();
        }
    }

    static Reply execute(DbSession db, Operation op, Request req) throws SQLException {
        boolean read=req.objectType.equals("SELECT");
        if (db.readOnly || !db.transaction || db.conn.getAutoCommit() || db.cockroach ||
                !(db.engine.equals("mysql") || db.engine.equals("postgresql")) ||
                (read ? req.batch.length!=1 : !req.objectType.isEmpty()) ||
                req.batch.length==0 || req.batch.length>500 || !req.sql.isEmpty())
            throw new SQLException("分批脚本要求独立的可写事务");
        Reply out = new Reply();
        try (Statement stmt=db.conn.createStatement()) {
            op.watch(stmt);
            for (String[] row : req.batch) {
                try {
                    op.check();
                    if (row.length!=1 || row[0]==null) throw new SQLException("无效的脚本批次");
                    if (read) {
                        discard(db,op,stmt,row[0]);
                        out.affected++;
                        continue;
                    }
                    SqlText.Parsed parsed=SqlText.single(row[0],db.engine,false,false,true);
                    switch (parsed.verb()) {
                        case "INSERT","UPDATE","DELETE","REPLACE" -> {}
                        default -> throw new SQLException("脚本批次仅支持普通 DML");
                    }
                    op.execute(() -> stmt.executeUpdate(parsed.sql()));
                    out.affected++;
                } catch (SQLException failed) {
                    out.error = "脚本批次中的第 " + (out.affected+1) + " 条语句失败";
                    out.sqlState = failed.getSQLState();
                    out.errorCode = failed.getErrorCode();
                    if (DbSession.optional(db.conn::isClosed,false)) out.sqlState="08006";
                    break;
                }
            }
        }
        return out;
    }
}
