package studio

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

// The desktop picker grants one file. PathError and LinkError include
// absolute paths, including temporary files, in their Error strings.
func databaseFileIOError(err error) error {
	if err == nil {
		return nil
	}
	var path *os.PathError
	var link *os.LinkError
	if !errors.As(err, &path) && !errors.As(err, &link) {
		return err
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("所选文件或目录不存在，请重新选择 (%w)", os.ErrNotExist)
	case errors.Is(err, os.ErrPermission):
		return fmt.Errorf("无法访问所选文件，请检查权限或文件占用情况 (%w)", os.ErrPermission)
	case errors.Is(err, os.ErrExist):
		return fmt.Errorf("目标文件已存在，请重新选择保存位置 (%w)", os.ErrExist)
	default:
		return errors.New("本机文件读写失败，请检查文件、目录权限、文件占用和可用空间")
	}
}

// Use only allowlisted categories and typed status codes. A JDBC exception
// can quote both SQL and the *existing* row in a uniqueness conflict.
func databaseFileDriverError(r p.DBResponse, err error, hint string) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, errDatabaseGone):
		return errDatabaseGone
	case r.TransactionLost:
		hint = "原事务已失效，请核对写入结果"
	case r.Lost || r.ResetRequired:
		hint = "连接状态已变化，请重新连接并核对结果"
	}
	return databaseErrorSummary(r, hint)
}

func (t *databaseTransfer) fileRequest(ctx context.Context, id string, q p.DBRequest) (p.DBResponse, error) {
	r, err := t.studio.DatabaseRun(ctx, id, q)
	if err == nil {
		return r, nil
	}
	hint := ""
	switch r.SQLState {
	case "22001":
		hint = "字段内容过长，请核对目标列长度"
	case "22003":
		hint = "数值超出目标列的范围或精度"
	case "22007", "22008":
		hint = "日期或时间格式、范围不正确"
	case "22018":
		hint = "参数与字段类型不匹配"
	case "23502":
		hint = "必填列缺少值"
	case "23503":
		hint = "外键约束失败"
	case "23514":
		hint = "检查约束失败"
	}
	return r, databaseFileDriverError(r, err, hint)
}

var fileParameterIndex = regexp.MustCompile(`第 ([1-9][0-9]{0,3}) 个参数与字段类型`)

// SqlText.bind identifies a parameter by its one-based index. Render the
// column from the approved mapping, never a substring of the exception.
func (plan databaseInsertPlan) parameterHint(req DatabaseImport, response p.DBResponse) string {
	if response.SQLState != "22018" {
		return ""
	}
	m := fileParameterIndex.FindStringSubmatch(response.Error)
	if m == nil {
		return ""
	}
	n, _ := strconv.Atoi(m[1])
	if n > len(plan.indexes) || n > len(plan.request.ParamTypes) || plan.indexes[n-1] < 0 || plan.indexes[n-1] >= len(req.Mapping) {
		return ""
	}
	return fmt.Sprintf("，列 %.128q（%.80q）", req.Mapping[plan.indexes[n-1]], plan.request.ParamTypes[n-1])
}

var (
	queryFileLine   = regexp.MustCompile(`(?i)\b(?:error on line|in line|at line)[ :]+([1-9][0-9]{0,11})\b`)
	queryFileColumn = regexp.MustCompile(`(?im)^(?:conversion error for|error when converting) column "([\p{L}_][\p{L}\p{N}_ ]{0,63})"`)
	queryFileType   = regexp.MustCompile(`(?i)\bto (?:type )?['"]?(bigint|integer|smallint|tinyint|hugeint|u?int(?:2|4|8|16|32|64|128)?|float|double|decimal|boolean|varchar|date|time|timestamp|uuid)\b`)
)

// DuckDB errors may include a source path, complete malformed record,
// SQL and filter values. Parse bounded location/type hints only.
func queryFileDriverError(r p.DBResponse, err error, q DatabaseFileFilter) error {
	raw := err.Error()
	raw = raw[:min(len(raw), 4096)]
	lower := strings.ToLower(raw)
	hint := "读取失败，请检查文件格式、字段和筛选条件"
	switch {
	case strings.Contains(lower, "conversion error"), strings.Contains(lower, "could not convert"), strings.Contains(lower, "could not cast"):
		hint = "类型转换失败"
		if q.Field != "" {
			hint += fmt.Sprintf("，筛选列 %.128q", q.Field)
		} else if col := queryFileColumn.FindStringSubmatch(raw); col != nil {
			hint += fmt.Sprintf("，列 %q", col[1])
		}
		if typ := queryFileType.FindStringSubmatch(raw); typ != nil {
			hint += "，目标类型 " + strings.ToUpper(typ[1])
		}
		hint += "。请核对筛选值或尝试全部按文本读取"
	case strings.Contains(lower, "out of memory"):
		hint = "查询内存不足，请缩小文件或减少排序、分组"
	case strings.Contains(lower, "io error"), strings.Contains(lower, "permission"):
		hint = "无法读取文件，请核对文件和访问权限"
	case strings.Contains(lower, "binder error"):
		hint = "字段或比较类型不匹配，请重新读取文件并核对筛选条件"
	case strings.Contains(lower, "invalid input"), strings.Contains(lower, "csv error"), strings.Contains(lower, "malformed"):
		hint = "文件解析失败，请核对格式、编码与列数"
	}
	if line := queryFileLine.FindStringSubmatch(raw); line != nil {
		hint = "文件第 " + line[1] + " 行，" + hint
	}
	return databaseFileDriverError(r, err, hint)
}
