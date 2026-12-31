package studio

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	p "work-studio/pkg/agentprotocol"
)

type DatabaseRowTable struct {
	SessionID string `json:"sessionId"`
	Catalog   string `json:"catalog"`
	Schema    string `json:"schema"`
	Table     string `json:"table"`
}

type DatabaseRowFilter struct {
	Column   string `json:"column"`
	Operator string `json:"operator"`
	Value    string `json:"value"`
}

type DatabaseRowComparison struct {
	Source  DatabaseRowTable    `json:"source"`
	Target  DatabaseRowTable    `json:"target"`
	Keys    []string            `json:"keys"`
	Filters []DatabaseRowFilter `json:"filters"`
	Limit   int                 `json:"limit"`
}

type DatabaseRowProgress struct {
	SessionID   string `json:"sessionId"`
	Stage       string `json:"stage"`
	SourceRows  int    `json:"sourceRows"`
	TargetRows  int    `json:"targetRows"`
	Differences int    `json:"differences"`
	ElapsedMS   int64  `json:"elapsedMs"`
}

type DatabaseRowDifference struct {
	Kind    string             `json:"kind"`
	Key     string             `json:"key"`
	Fields  []DatabaseRowField `json:"fields"`
	Omitted int                `json:"omitted"`
}

type DatabaseRowField struct {
	Column  string  `json:"column"`
	Source  *string `json:"source"`
	Target  *string `json:"target"`
	Clipped bool    `json:"clipped"`
}

type DatabaseRowComparisonResult struct {
	SourceRows  int                     `json:"sourceRows"`
	TargetRows  int                     `json:"targetRows"`
	Equal       int                     `json:"equal"`
	SourceOnly  int                     `json:"sourceOnly"`
	TargetOnly  int                     `json:"targetOnly"`
	Different   int                     `json:"different"`
	Preview     []DatabaseRowDifference `json:"preview"`
	SQL         string                  `json:"sql"`
	Deletes     string                  `json:"deletes"`
	SQLDisabled string                  `json:"sqlDisabled"`
	ElapsedMS   int64                   `json:"elapsedMs"`
}

type compareRead func(context.Context, string, p.DBRequest) (p.DBResponse, error)

// DatabaseCompareRows reserves both inspection sessions until their cursors
// have been released. Even cancellation between pages must stop both sides.
func (s *Studio) DatabaseCompareRows(ctx context.Context, req DatabaseRowComparison, report func(DatabaseRowProgress)) (DatabaseRowComparisonResult, error) {
	var empty DatabaseRowComparisonResult
	if req.Source.SessionID == req.Target.SessionID {
		return empty, errors.New("请选择两个独立的只读检查连接")
	}
	engine, err := s.databaseInspectionEngine(req.Source.SessionID)
	if err != nil {
		return empty, err
	}
	other, err := s.databaseInspectionEngine(req.Target.SessionID)
	if err != nil {
		return empty, err
	}
	if engine != other || (engine != "mysql" && engine != "postgresql" && engine != "h2") {
		return empty, errors.New("数据对比仅支持同一引擎的 MySQL、PostgreSQL 或 H2 数据表")
	}
	shared, cancel := context.WithCancel(ctx)
	defer cancel()
	var sides [2]*compareCursor
	for i, table := range []DatabaseRowTable{req.Source, req.Target} {
		child, transfer, err := s.beginDatabaseTransfer(shared, table.SessionID, nil)
		if err != nil {
			return empty, err
		}
		defer transfer.finish()
		stop := context.AfterFunc(child, cancel)
		defer stop()
		read := environmentRead{catalog: table.Catalog, schema: table.Schema}.reader(s)
		sides[i] = &compareCursor{ctx: child, table: table, read: read, label: []string{"源表", "目标表"}[i]}
	}
	return compareDatabaseRows(engine, req, sides, report)
}

func compareDatabaseRows(engine string, req DatabaseRowComparison, sides [2]*compareCursor, report func(DatabaseRowProgress)) (DatabaseRowComparisonResult, error) {
	var empty DatabaseRowComparisonResult
	if req.Limit == 0 {
		req.Limit = 100_000
	}
	if req.Limit < 1 || req.Limit > 1_000_000 {
		return empty, errors.New("单表对比上限为 1 至 100 万行")
	}
	start := time.Now()
	var last time.Time
	var result DatabaseRowComparisonResult
	update := func(stage string) {
		if report == nil || stage == "读取数据" && time.Since(last) < 150*time.Millisecond {
			return
		}
		last = time.Now()
		report(DatabaseRowProgress{
			SessionID: req.Source.SessionID, Stage: stage,
			SourceRows: sides[0].count, TargetRows: sides[1].count,
			Differences: result.SourceOnly + result.TargetOnly + result.Different,
			ElapsedMS:   time.Since(start).Milliseconds(),
		})
	}
	update("检查表结构")
	var meta [2]p.DBResponse
	for i, cur := range sides {
		defer cur.release()
		desc, err := cur.describe()
		if err != nil {
			return empty, err
		}
		meta[i] = desc
	}
	plan, err := planRowComparison(engine, req, meta)
	if err != nil {
		return empty, err
	}
	diff := newRowDifferences(plan, &result)
	for i, cur := range sides {
		cur.plan = plan
		cur.sql = plan.selectSQL(i)
	}
	update("打开只读游标")
	if err = mergeDatabaseRows(sides[0], sides[1], diff, func() { update("读取数据") }); err != nil {
		return empty, err
	}
	// A DDL change can invalidate the selected key or turn a column into a
	// generated one. Never show a script based on that outdated definition.
	update("复核表结构")
	for i, cur := range sides {
		after, err := cur.describe()
		if err != nil {
			return empty, err
		}
		before := meta[i]
		if !reflect.DeepEqual(before.Columns, after.Columns) || !reflect.DeepEqual(before.Indexes, after.Indexes) {
			return empty, fmt.Errorf("%s结构或索引发生变化，请重新对比", cur.label)
		}
	}
	// PostgreSQL's traditional inheritance doesn't extend a parent's key
	// to child tables, even though UPDATE and DELETE include child rows.
	checkScope := engine == "postgresql" || engine == "mysql" && !plan.coversPrimary()
	if result.SQLDisabled == "" && result.SourceOnly+result.TargetOnly+result.Different > 0 && checkScope {
		unique, err := sides[1].verifyUnique()
		if err != nil {
			return empty, err
		}
		if !unique {
			diff.disable("未确认目标键具有完整、无条件的唯一约束，仅提供差异")
		}
	}
	for _, cur := range sides {
		if err := cur.ctx.Err(); err != nil {
			return empty, err
		}
	}
	diff.finish()
	result.SourceRows, result.TargetRows = sides[0].count, sides[1].count
	result.ElapsedMS = time.Since(start).Milliseconds()
	return result, nil
}
