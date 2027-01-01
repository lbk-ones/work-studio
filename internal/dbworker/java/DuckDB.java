import java.sql.*;
import java.util.*;

final class DuckDB {
    // Overloaded macros can share both their argument names and function_oid.
    // Preserve existing IDs for untyped macros, include types when declared.
    private static final String SIGNATURE = """
        CASE WHEN function_type NOT IN ('macro','table_macro') THEN function_type||' '||COALESCE(parameter_types::VARCHAR,'[]')
             WHEN list_count(parameter_types)>0 THEN parameters::VARCHAR||' '||parameter_types::VARCHAR
             ELSE parameters::VARCHAR END
        """;

    static void functions(Metadata m) throws SQLException {
        Request r = m.req;
        String sql = "SELECT function_name,"+SIGNATURE+" FROM duckdb_functions() "+
            "WHERE database_name=? AND schema_name=? AND NOT internal "+
            (r.search.isEmpty() ? "" : "AND contains(lower(function_name),?) ")+
            "ORDER BY function_name,2 LIMIT "+(r.limit+1)+" OFFSET "+r.offset;
        m.select(sql,row -> m.addPageItem(new DbObject(m.catalog,m.schema,row.getString(1),"FUNCTION",
            row.getString(2),"",row.getString(2))),r.search.isEmpty() ? new String[]{m.catalog,m.schema}
                : new String[]{m.catalog,m.schema,r.search});
    }

    static Reply function(Metadata m) throws SQLException {
        Request r = m.req;
        Reply[] result = new Reply[1];
        // Count before filtering by signature. Replaying just one declaration
        // with OR REPLACE would delete the other overloads.
        String sql = "SELECT * FROM (SELECT "+SIGNATURE+" AS signature,return_type,description,macro_definition,"+
            "function_type,parameters,list_count(parameter_types)>0 AS typed,count(*) OVER () AS overloads "+
            "FROM duckdb_functions() WHERE database_name=? AND schema_name=? AND function_name=? AND NOT internal) f "+
            "WHERE ?='' OR signature=? LIMIT 2";
        m.select(sql,row -> {
            if (result[0] != null) throw new SQLException("存在多个同名函数，请选择具体重载");
            String body = row.getString(4);
            if (body == null) {
                String type = row.getString(2);
                result[0] = RoutineDetails.reply(row.getString(1)+(type == null ? "" : " → "+type)+
                    "\n"+Objects.toString(row.getString(3),""));
            } else if (row.getBoolean(7) || row.getInt(8)>1) {
                result[0] = RoutineDetails.reply("宏 "+r.table+" "+row.getString(1)+"\n"+body);
            } else {
                List<String> params = new ArrayList<>();
                for (Object name : (Object[])row.getArray(6).getArray()) params.add(m.db.quote(name.toString()));
                Reply out = new Reply();
                out.ddl = "CREATE OR REPLACE MACRO "+m.db.qualified(r)+"("+String.join(", ",params)+
                    ") AS "+(row.getString(5).equals("table_macro") ? "TABLE " : "")+body+";";
                if (Wire.jsonBytes(out.ddl) > Wire.JSON_BUDGET) throw new SQLException("DDL 超出传输限制");
                out.message = "DuckDB 宏由函数体及参数元数据重建，仅供预览，参数声明可能不完整";
                result[0] = out;
            }
            return true;
        },m.catalog,m.schema,r.table,r.specificName,r.specificName);
        if (result[0] == null) throw new SQLException("找不到指定的函数或重载，请刷新对象列表");
        return result[0];
    }

    // The JDBC index rows have a null COLUMN_NAME even for ordinary
    // single-column indexes. Keep expression indexes intact.
    static void indexes(Metadata m, Map<String,DbIndex> indexes) throws SQLException {
        m.select("SELECT index_name,is_unique,unnest(expressions::VARCHAR[]),generate_subscripts(expressions::VARCHAR[],1) " +
            "FROM duckdb_indexes() WHERE database_name=? AND schema_name=? AND table_name=? ORDER BY index_name,4", row -> {
            String expression = row.getString(3);
            if (expression.startsWith("\"") && expression.endsWith("\""))
                expression = expression.substring(1,expression.length()-1).replace("\"\"","\"");
            m.addIndex(indexes,row.getString(1),row.getBoolean(2),expression);
            return true;
        },m.catalog,m.schema,m.req.table);
    }

    static String definition(Metadata m) throws SQLException {
        String kind = m.req.objectType;
        String object = switch (kind) {
            case "INDEX" -> "index";
            case "SEQUENCE" -> "sequence";
            case "VIEW" -> "view";
            default -> "table";
        };
        String source = object.equals("index") ? "indexes" : object+"s";
        return m.scalar("SELECT sql FROM duckdb_"+source+"() WHERE database_name=? AND schema_name=? AND "+
            object+"_name=?",1,m.catalog,m.schema,m.req.table);
    }
}
