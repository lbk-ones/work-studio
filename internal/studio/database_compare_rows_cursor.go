package studio

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	p "work-studio/pkg/agentprotocol"
)

const rowComparePageSize = 500

type compareCursor struct {
	ctx                        context.Context
	read                       compareRead
	table                      DatabaseRowTable
	label, worker, sql, cursor string
	plan                       *comparePlan
	columns                    []p.DBColumn
	rows                       [][]*string
	row                        []*string
	count                      int
	started                    bool
}

func (c *compareCursor) release() {
	if c.cursor == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), 15*time.Second)
	defer cancel()
	_, _ = c.read(ctx, c.table.SessionID, p.DBRequest{Action: "release", Cursor: c.cursor, Timeout: 10})
}

func (c *compareCursor) run(req p.DBRequest) (p.DBResponse, error) {
	if err := c.ctx.Err(); err != nil {
		return p.DBResponse{}, err
	}
	res, err := c.read(c.ctx, c.table.SessionID, req)
	if res.Cursor != "" {
		if c.cursor != "" && c.cursor != res.Cursor {
			c.release()
			c.cursor = res.Cursor
			return res, fmt.Errorf("%s读取期间游标发生变化", c.label)
		}
		c.cursor = res.Cursor
	}
	if err != nil {
		return res, fmt.Errorf("%s读取失败：%w", c.label, err)
	}
	if res.Error != "" {
		return res, fmt.Errorf("%s读取失败：%s", c.label, res.Error)
	}
	if !res.ReadOnly || res.SessionID != c.table.SessionID || res.InTransaction || res.ResetRequired ||
		res.TransactionLost || res.Lost || c.worker != "" && c.worker != res.WorkerID {
		return res, fmt.Errorf("%s的只读会话或事务状态异常，请重新选择连接", c.label)
	}
	c.worker = res.WorkerID
	if res.Truncated {
		return res, fmt.Errorf("%s含被截断的字段，无法可靠对比", c.label)
	}
	return res, nil
}

func (c *compareCursor) describe() (p.DBResponse, error) {
	table := c.table
	if table.Table == "" || !compareIdentifier(table.Table) || !compareIdentifier(table.Catalog) || !compareIdentifier(table.Schema) {
		return p.DBResponse{}, fmt.Errorf("%s名称无效", c.label)
	}
	res, err := c.run(p.DBRequest{Action: "describe", Catalog: table.Catalog, Schema: table.Schema, Table: table.Table, ObjectType: "TABLE", Timeout: 30})
	if err == nil && (res.More || res.Cursor != "" || len(res.Columns) == 0) {
		return res, fmt.Errorf("%s元数据不完整", c.label)
	}
	return res, err
}

func (c *compareCursor) page() error {
	plan := c.plan
	q := p.DBRequest{Action: "fetch", Cursor: c.cursor, Limit: rowComparePageSize, Timeout: 120}
	if !c.started {
		q.Action, q.SQL, q.Params, q.ParamTypes = "export", c.sql, plan.params, plan.paramTypes
	}
	res, err := c.run(q)
	if err != nil {
		return err
	}
	if res.More != (res.Cursor != "") || (res.More || c.started) && len(res.Rows) == 0 || len(res.Rows) > q.Limit {
		return fmt.Errorf("%s返回了无效的游标或分页信息", c.label)
	}
	if len(res.Columns) != len(plan.fields) || c.started && !reflect.DeepEqual(c.columns, res.Columns) {
		return fmt.Errorf("%s返回的字段数量或类型发生变化", c.label)
	}
	if !c.started {
		for i, f := range plan.fields {
			if f.Name != res.Columns[i].Name {
				return fmt.Errorf("%s字段 %q 的返回顺序或名称发生变化", c.label, f.Name)
			}
		}
		c.columns = res.Columns
	}
	c.rows, c.cursor, c.started = res.Rows, res.Cursor, true
	return nil
}

func (c *compareCursor) advance() error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	if len(c.rows) == 0 && (!c.started || c.cursor != "") {
		if err := c.page(); err != nil {
			return err
		}
	}
	if len(c.rows) == 0 {
		c.row = nil
		return nil
	}
	next := c.rows[0]
	c.rows = c.rows[1:]
	if c.count >= c.plan.limit {
		return fmt.Errorf("%s超过 %d 行上限，请按键缩小范围或提高上限", c.label, c.plan.limit)
	}
	if len(next) != len(c.plan.fields) {
		return fmt.Errorf("%s行数据不完整", c.label)
	}
	for _, k := range c.plan.keys {
		f, v := c.plan.fields[k], next[k]
		if v == nil || strings.TrimSpace(*v) == "" {
			return fmt.Errorf("%s第 %d 行的键字段 %q 为空，请选择非空唯一键", c.label, c.count+1, f.Name)
		}
		if (f.kind == "integer" || f.kind == "decimal") && !validRowNumber(*v, f.kind == "integer") ||
			f.kind == "uuid" && !rowUUID.MatchString(*v) {
			return fmt.Errorf("%s的键字段 %q 存在无法精确排序的值", c.label, f.Name)
		}
	}
	if c.row != nil {
		cmp := c.plan.compareKeys(c.row, next)
		if cmp == 0 {
			return fmt.Errorf("%s出现重复键，请补充唯一键字段", c.label)
		}
		if cmp > 0 {
			return fmt.Errorf("%s返回的键顺序与精确排序不一致，请改用其他唯一键", c.label)
		}
	}
	c.row = next
	c.count++
	return nil
}

// Compare exact decimal representations without a conversion through float64.
// Fractions are stripped of trailing zeroes so 1.00 and 1.0 denote one key.
func compareRowNumbers(a, b string) int {
	if a == b {
		return 0
	}
	parts := func(v string) (bool, string, string) {
		v, negative := strings.CutPrefix(v, "-")
		whole, fraction, _ := strings.Cut(v, ".")
		whole, fraction = strings.TrimLeft(whole, "0"), strings.TrimRight(fraction, "0")
		return negative && (whole != "" || fraction != ""), whole, fraction
	}
	an, ai, af := parts(a)
	bn, bi, bf := parts(b)
	if an != bn {
		if an {
			return -1
		}
		return 1
	}
	cmp := len(ai) - len(bi)
	if cmp == 0 {
		cmp = strings.Compare(ai, bi)
	}
	if cmp == 0 {
		cmp = strings.Compare(af, bf)
	}
	if an {
		return -cmp
	}
	return cmp
}

func (p *comparePlan) compareKeys(a, b []*string) int {
	for _, k := range p.keys {
		left, right := *a[k], *b[k]
		cmp := strings.Compare(left, right)
		if cmp == 0 {
			continue
		}
		if kind := p.fields[k].kind; kind == "integer" || kind == "decimal" {
			cmp = compareRowNumbers(left, right)
		}
		if cmp != 0 {
			return cmp
		}
	}
	return 0
}

func (f compareField) equal(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b || f.kind == "decimal" && validRowNumber(*a, false) && validRowNumber(*b, false) && compareRowNumbers(*a, *b) == 0
}

// Merge two forward-only cursors, retaining just the current pages and the
// preceding key for each stream. Exhaust both even after the sample fills.
func mergeDatabaseRows(left, right *compareCursor, diff *rowDifferences, progress func()) error {
	for _, cur := range []*compareCursor{left, right} {
		if err := cur.advance(); err != nil {
			return err
		}
	}
	if !reflect.DeepEqual(compareMetadata(left.columns), compareMetadata(right.columns)) {
		return errors.New("两端 JDBC 返回的字段类型不一致，请检查驱动和连接设置")
	}
	for left.row != nil || right.row != nil {
		cmp := 0
		switch {
		case right.row == nil:
			cmp = -1
		case left.row == nil:
			cmp = 1
		default:
			cmp = left.plan.compareKeys(left.row, right.row)
		}
		switch {
		case cmp < 0:
			diff.record(left.row, nil)
		case cmp > 0:
			diff.record(nil, right.row)
		default:
			diff.record(left.row, right.row)
		}
		if cmp <= 0 {
			if err := left.advance(); err != nil {
				return err
			}
		}
		if cmp >= 0 {
			if err := right.advance(); err != nil {
				return err
			}
		}
		if (left.count+right.count)%128 < 2 {
			progress()
		}
	}
	return nil
}

func compareMetadata(columns []p.DBColumn) []p.DBColumn {
	out := make([]p.DBColumn, len(columns))
	for i, f := range columns {
		out[i] = p.DBColumn{Name: f.Name, Type: strings.ToUpper(f.Type), JDBCType: f.JDBCType, Scale: f.Scale}
	}
	return out
}
