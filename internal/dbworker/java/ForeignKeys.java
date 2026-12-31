import java.sql.*;
import java.util.*;
import static java.sql.DatabaseMetaData.*;

// JDBC can interleave composite keys referencing the same parent, since its
// documented sort order puts KEY_SEQ ahead of the name. Keep both columns in
// one pair until after sorting; never infer the order from either table.
final class ForeignKeys {
    private record Target(String name, String catalog, String schema, String table, String onUpdate,
                          String onDelete) {}
    private record Group(Target target, int id) {}

    private final Metadata meta;
    private final Map<Group,List<ForeignColumn>> groups = new LinkedHashMap<>();
    private final Map<Group,Integer> occurrences = new HashMap<>();
    private int budget;
    private int exportedPairs;

    ForeignKeys(Metadata meta, int budget) {
        this.meta = meta;
        this.budget = budget;
    }

    List<DbForeignKey> load() throws SQLException {
        if (meta.db.cockroach) cockroach(meta.req.action.equals("exportedKeys"));
        else if (meta.db.engine.equals("yashandb")) yashan(meta.req.action.equals("exportedKeys"));
        else if (meta.req.action.equals("exportedKeys")) exported();
        else if (meta.db.sqlite) sqlite();
        else if (meta.db.engine.equals("opengauss") && meta.db.compatibility.equals("B")) openGaussB();
        else jdbc(false);
        List<DbForeignKey> result = new ArrayList<>();
        for (var entry : groups.entrySet()) {
            Target target = entry.getKey().target;
            List<ForeignColumn> columns = entry.getValue();
            columns.sort(Comparator.comparingInt(ForeignColumn::position));
            for (int i=0; i<columns.size(); i++) {
                if (columns.get(i).position() != i+1) throw new SQLException("外键列序号不完整");
            }
            result.add(new DbForeignKey(target.name,target.catalog,target.schema,target.table,
                target.onUpdate,target.onDelete,columns));
        }
        return result;
    }

    // One targeted lookup. In particular, older MySQL JDBC implementations
    // may iterate all tables and fetch SHOW CREATE TABLE for each one in
    // getExportedKeys. Keep the filtering and row limit on the server.
    private void exported() throws SQLException {
        switch (meta.db.engine) {
            case "mysql", "mariadb", "tidb" -> meta.select("""
                SELECT k.CONSTRAINT_NAME,k.TABLE_SCHEMA,k.TABLE_NAME,
                       r.UPDATE_RULE,r.DELETE_RULE,k.ORDINAL_POSITION,k.COLUMN_NAME,k.REFERENCED_COLUMN_NAME
                  FROM information_schema.KEY_COLUMN_USAGE k
                  JOIN information_schema.REFERENTIAL_CONSTRAINTS r
                    ON r.CONSTRAINT_SCHEMA=k.CONSTRAINT_SCHEMA AND r.CONSTRAINT_NAME=k.CONSTRAINT_NAME
                   AND r.TABLE_NAME=k.TABLE_NAME
                 WHERE k.REFERENCED_TABLE_SCHEMA=? AND k.REFERENCED_TABLE_NAME=?
                   AND BINARY k.REFERENCED_TABLE_SCHEMA=BINARY ? AND BINARY k.REFERENCED_TABLE_NAME=BINARY ?
                 ORDER BY k.TABLE_SCHEMA,k.TABLE_NAME,k.CONSTRAINT_NAME,k.ORDINAL_POSITION
                 LIMIT 4097
                """,rs -> {
                Target target = new Target(rs.getString(1),rs.getString(2),"",rs.getString(3),
                    rs.getString(4),rs.getString(5));
                return exportedColumn(target,rs);
            },meta.catalog,meta.req.table,meta.catalog,meta.req.table);
            case "postgresql" -> meta.select("""
                SELECT c.conname,n.nspname,t.relname,c.confupdtype,c.confdeltype,
                       k.pos,src.attname,ref.attname
                  FROM pg_catalog.pg_constraint c
                  JOIN pg_catalog.pg_class p ON p.oid=c.confrelid
                  JOIN pg_catalog.pg_namespace s ON s.oid=p.relnamespace
                  JOIN pg_catalog.pg_class t ON t.oid=c.conrelid
                  JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
                  CROSS JOIN LATERAL pg_catalog.generate_subscripts(c.conkey,1) k(pos)
                  JOIN pg_catalog.pg_attribute src ON src.attrelid=c.conrelid AND src.attnum=c.conkey[k.pos]
                  JOIN pg_catalog.pg_attribute ref ON ref.attrelid=c.confrelid AND ref.attnum=c.confkey[k.pos]
                 WHERE c.contype='f' AND s.nspname=? AND p.relname=?
                 ORDER BY n.nspname,t.relname,c.conname,k.pos
                 LIMIT 4097
                """,rs -> {
                Target target = new Target(rs.getString(1),meta.db.catalog,rs.getString(2),rs.getString(3),
                    pgRule(rs.getString(4)),pgRule(rs.getString(5)));
                return exportedColumn(target,rs);
            },meta.schema,meta.req.table);
            case "h2" -> jdbc(true);
            default -> throw new SQLFeatureNotSupportedException("当前驱动不支持反向外键查询");
        }
    }

    // Both SQL lookups order whole constraints together. Never return only
    // half a composite key. JDBC drivers can interleave rows (see above).
    private boolean exportedColumn(Target target, ResultSet row) throws SQLException {
        Group group = new Group(target,0);
        if (groups.size() >= 256 && !groups.containsKey(group)) {
            meta.out.truncated = true;
            return false;
        }
        add(group,row.getInt(6),row.getString(7),row.getString(8));
        return true;
    }

    // YashanDB 23.4 reports zero-based positions in ALL_CONS_COLUMNS.
    // Match the two halves by ordinal, never by the order of table fields.
    // The driver can return an empty imported-key set for existing keys.
    private void yashan(boolean exported) throws SQLException {
        String target = exported ? "f.owner,f.table_name" : "p.owner,p.table_name";
        String filter = exported ? "p.owner=? AND p.table_name=?" : "f.owner=? AND f.table_name=?";
        if (meta.schema.isEmpty() || meta.req.table.isEmpty()) throw new SQLException("请选择模式与表");
        meta.select("""
            SELECT f.constraint_name,%s,f.update_rule,f.delete_rule,
                   src.position+1,src.column_name,ref.column_name
              FROM ALL_CONSTRAINTS f
              JOIN ALL_CONSTRAINTS p ON p.owner=f.r_owner AND p.constraint_name=f.r_constraint_name
              JOIN ALL_CONS_COLUMNS src ON src.owner=f.owner AND src.table_name=f.table_name
                   AND src.constraint_name=f.constraint_name
              JOIN ALL_CONS_COLUMNS ref ON ref.owner=p.owner AND ref.table_name=p.table_name
                   AND ref.constraint_name=p.constraint_name AND ref.position=src.position
             WHERE f.constraint_type='R' AND %s
             ORDER BY 2,3,1,6 FETCH FIRST 4097 ROWS ONLY
            """.formatted(target,filter),rs -> {
            Target related = new Target(rs.getString(1),"",rs.getString(2),rs.getString(3),
                                        rs.getString(4),rs.getString(5));
            if (exported) return exportedColumn(related,rs);
            if (++exportedPairs > 4096) throw new SQLException("外键超过 4096 对列");
            add(new Group(related,0),rs.getInt(6),rs.getString(7),rs.getString(8));
            return true;
        },meta.schema,meta.req.table);
    }

    private void cockroach(boolean exported) throws SQLException {
        // Constraint names are scoped to a table. Join on both table names
        // and match composite-key positions, including non-PK unique targets.
        String target = exported ? "k.table_schema,k.table_name" : "p.table_schema,p.table_name";
        String filter = exported ? "p.table_schema=? AND p.table_name=?" : "k.table_schema=? AND k.table_name=?";
        meta.select("""
            SELECT r.constraint_name,%s,r.update_rule,r.delete_rule,
                   k.ordinal_position,k.column_name,p.column_name
              FROM information_schema.referential_constraints r
              JOIN information_schema.key_column_usage k
                ON k.constraint_schema=r.constraint_schema AND k.constraint_name=r.constraint_name
               AND k.table_name=r.table_name
              JOIN information_schema.key_column_usage p
                ON p.constraint_schema=r.unique_constraint_schema AND p.constraint_name=r.unique_constraint_name
               AND p.table_name=r.referenced_table_name AND p.ordinal_position=k.position_in_unique_constraint
             WHERE %s
             ORDER BY 2,3,1,6 LIMIT 4097
            """.formatted(target,filter),rs -> {
            Target related = new Target(rs.getString(1),meta.db.catalog,rs.getString(2),rs.getString(3),
                                         rs.getString(4),rs.getString(5));
            if (exported) return exportedColumn(related,rs);
            add(new Group(related,0),rs.getInt(6),rs.getString(7),rs.getString(8));
            return true;
        },meta.schema,meta.req.table);
    }

    private void openGaussB() throws SQLException {
        // getImportedKeys fails in Dolphin mode and can abort the current
        // transaction. Read the native constraint arrays directly, using the
        // same subscript for each local/referenced column pair.
        meta.select("""
            SELECT k.conname,n.nspname,p.relname,k.confupdtype,k.confdeltype,k.pos,src.attname,ref.attname
              FROM (
                    SELECT c.conname,c.conrelid,c.confrelid,c.conkey,c.confkey,c.confupdtype,c.confdeltype,
                           pg_catalog.generate_subscripts(c.conkey,1) AS pos
                      FROM pg_catalog.pg_constraint c
                      JOIN pg_catalog.pg_class t ON t.oid=c.conrelid
                      JOIN pg_catalog.pg_namespace s ON s.oid=t.relnamespace
                     WHERE c.contype='f' AND s.nspname=COALESCE(NULLIF(?,''),current_schema()) AND t.relname=?
                   ) k
              JOIN pg_catalog.pg_class p ON p.oid=k.confrelid
              JOIN pg_catalog.pg_namespace n ON n.oid=p.relnamespace
              JOIN pg_catalog.pg_attribute src ON src.attrelid=k.conrelid AND src.attnum=k.conkey[k.pos]
              JOIN pg_catalog.pg_attribute ref ON ref.attrelid=k.confrelid AND ref.attnum=k.confkey[k.pos]
             ORDER BY k.conname,k.pos
            """,rs -> {
            Target target = new Target(rs.getString(1),meta.db.catalog,rs.getString(2),rs.getString(3),
                pgRule(rs.getString(4)),pgRule(rs.getString(5)));
            add(new Group(target,0),rs.getInt(6),rs.getString(7),rs.getString(8));
            return true;
        },meta.schema,meta.req.table);
    }

    private static String pgRule(String code) {
        return switch (code) {
            case "a" -> "NO ACTION";
            case "r" -> "RESTRICT";
            case "c" -> "CASCADE";
            case "n" -> "SET NULL";
            case "d" -> "SET DEFAULT";
            default -> "";
        };
    }

    private void jdbc(boolean exported) throws SQLException {
        String owner = meta.db.mysql || meta.schema.isEmpty() ? null : meta.schema;
        DatabaseMetaData md = meta.db.conn.getMetaData();
        String other = exported ? "FKTABLE_" : "PKTABLE_";
        try (ResultSet rs = exported ? md.getExportedKeys(meta.jdbcCatalog(),owner,meta.req.table)
                                     : md.getImportedKeys(meta.jdbcCatalog(),owner,meta.req.table)) {
            if (rs == null) throw new SQLFeatureNotSupportedException();
            meta.eachRow(rs,row -> {
                String name = Objects.toString(row.getString("FK_NAME"),"");
                String catalog = row.getString(other+"CAT"), schema = row.getString(other+"SCHEM");
                if (meta.db.mysql && (catalog == null || catalog.isEmpty()) && schema != null) {
                    catalog = schema;
                    schema = "";
                }
                // These JDBC keys are read only in the active internal
                // catalog. A reference to another database keeps that parent.
                if (meta.db.hasCatalogParent()) schema = meta.schema;
                Target target = new Target(name,catalog == null ? meta.catalog : catalog,schema,
                    row.getString(other+"NAME"),rule(row,"UPDATE_RULE"),rule(row,"DELETE_RULE"));
                int position = row.getInt("KEY_SEQ");
                // Some drivers omit FK_NAME. Separate repeated ordinals rather
                // than merging all anonymous constraints onto the same table.
                int id = name.isEmpty() ? occurrences.merge(new Group(target,position),1,Integer::sum) : 0;
                add(new Group(target,id),position,row.getString("FKCOLUMN_NAME"),row.getString("PKCOLUMN_NAME"));
                return true;
            });
        }
    }

    private static String rule(ResultSet row, String label) throws SQLException {
        int code = row.getInt(label);
        if (row.wasNull()) return "";
        return switch (code) {
            case importedKeyCascade -> "CASCADE";
            case importedKeyRestrict -> "RESTRICT";
            case importedKeySetNull -> "SET NULL";
            case importedKeySetDefault -> "SET DEFAULT";
            case importedKeyNoAction -> "NO ACTION";
            default -> "";
        };
    }

    private void sqlite() throws SQLException {
        // PRAGMA identifies constraints by id, including anonymous constraints.
        // REFERENCES parent without explicit column names means the parent's
        // primary key in key order, which can differ from the table order.
        meta.select("""
            SELECT fk.id, fk.seq+1, fk."table", fk."from",
                   COALESCE(fk."to", (SELECT c.name FROM pragma_table_info(fk."table", ?) c
                                       WHERE c.pk=fk.seq+1)),
                   fk.on_update, fk.on_delete
              FROM pragma_foreign_key_list(?, ?) fk
             ORDER BY fk.id, fk.seq
            """, rs -> {
            Target target = new Target("",meta.catalog,"",rs.getString(3),rs.getString(6),rs.getString(7));
            add(new Group(target,rs.getInt(1)),rs.getInt(2),rs.getString(4),rs.getString(5));
            return true;
        },meta.catalog,meta.req.table,meta.catalog);
    }

    private void add(Group group, int position, String local, String referenced) throws SQLException {
        if (meta.req.action.equals("exportedKeys") && ++exportedPairs > 4096)
            throw new SQLException("反向外键超过 4096 对列，请选择范围更小的表");
        Target target = group.target;
        if (position < 1 || position > Wire.MAX_COLUMNS || target.table == null || local == null)
            throw new SQLException("外键元数据不完整");
        List<ForeignColumn> columns = groups.computeIfAbsent(group,k -> new ArrayList<>());
        if (columns.isEmpty()) {
            budget -= 192 + Wire.jsonBytes(target.name) + Wire.jsonBytes(target.catalog)
                + Wire.jsonBytes(target.schema) + Wire.jsonBytes(target.table)
                + Wire.jsonBytes(target.onUpdate) + Wire.jsonBytes(target.onDelete);
        }
        budget -= 32 + Wire.jsonBytes(local) + Wire.jsonBytes(referenced);
        if (budget < 0 || groups.size() > Wire.MAX_COLUMNS || columns.size() >= Wire.MAX_COLUMNS)
            throw new SQLException("外键信息超出单页限制");
        columns.add(new ForeignColumn(position,local,referenced));
    }
}
