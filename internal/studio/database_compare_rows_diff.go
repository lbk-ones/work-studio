package studio

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	rowSampleCount  = 40
	rowSampleBytes  = 128 << 10
	rowSampleFields = 24
	rowScriptCount  = 1000
	rowScriptBytes  = 1 << 20
	rowWriteHeader  = "-- 源表 → 目标表。请在目标库事务中逐条审核，每条应影响 1 行。\n" +
		"-- 若记录已有变化或执行失败，请回滚并重新对比。显式写入标识值后请检查序列。\n"
	rowDeleteHeader = "-- 危险操作。以下行仅在目标范围内可见，请核对源表权限、筛选范围和级联删除。\n" +
		"-- 每条应影响 1 行，如有冲突请回滚并重新对比。\n"
	rowEpochHeader = "-- MySQL TIMESTAMP 建议在 UTC 会话执行。夏令时等导致时间戳无法往返时，相关语句会影响 0 行，请回滚。\n"
)

type rowDifferences struct {
	plan            *comparePlan
	result          *DatabaseRowComparisonResult
	sampleBytes     [3]int
	writes, deletes strings.Builder
	notice          string
}

func newRowDifferences(plan *comparePlan, result *DatabaseRowComparisonResult) *rowDifferences {
	result.SQLDisabled = plan.noSQL
	diff := &rowDifferences{plan: plan, result: result}
	for _, f := range plan.fields {
		if f.kind == "epoch" {
			diff.notice = rowEpochHeader
			break
		}
	}
	return diff
}

func (d *rowDifferences) record(source, target []*string) {
	r := d.result
	kind, bucket, n := "different", 0, 0
	switch {
	case source == nil:
		r.TargetOnly++
		kind, bucket, n = "target", 2, r.TargetOnly
	case target == nil:
		r.SourceOnly++
		kind, bucket, n = "source", 1, r.SourceOnly
	default:
		changed := false
		for i, f := range d.plan.fields {
			if !f.equal(source[i], target[i]) {
				changed = true
				break
			}
		}
		if !changed {
			r.Equal++
			return
		}
		r.Different++
		n = r.Different
	}
	if n <= rowSampleCount && d.sampleBytes[bucket] < rowSampleBytes {
		d.sample(source, target, kind, bucket)
	}
	if r.SQLDisabled != "" {
		return
	}
	if r.SourceOnly+r.TargetOnly+r.Different > rowScriptCount {
		d.disable("差异超过 1000 行，已省略整份 SQL，请缩小范围后重试")
		return
	}
	sql, err := d.plan.statement(source, target)
	if err != nil {
		d.disable(err.Error())
		return
	}
	if d.writes.Len()+d.deletes.Len()+len(sql)+len(rowWriteHeader)+len(rowDeleteHeader)+2*len(d.notice) > rowScriptBytes {
		d.disable("同步 SQL 超过 1 MiB，已省略整份 SQL，请缩小范围后重试")
		return
	}
	if source == nil {
		d.deletes.WriteString(sql)
	} else {
		d.writes.WriteString(sql)
	}
}

func (d *rowDifferences) disable(reason string) {
	d.result.SQLDisabled = reason
	d.writes.Reset()
	d.deletes.Reset()
}

func (d *rowDifferences) finish() {
	if d.result.SQLDisabled != "" {
		return
	}
	if d.writes.Len() > 0 {
		d.result.SQL = rowWriteHeader + d.notice + d.writes.String()
	}
	if d.deletes.Len() > 0 {
		d.result.Deletes = rowDeleteHeader + d.notice + d.deletes.String()
	}
}

func rowClip(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit] + "…"
}

func (d *rowDifferences) sample(source, target []*string, kind string, bucket int) {
	row := source
	if row == nil {
		row = target
	}
	var key strings.Builder
	for _, k := range d.plan.keys {
		if key.Len() != 0 {
			key.WriteString(" / ")
		}
		key.WriteString(d.plan.fields[k].Name)
		key.WriteString(" = ")
		key.WriteString(strconv.Quote(rowClip(*row[k], 160)))
	}
	item := DatabaseRowDifference{Kind: kind, Key: rowClip(key.String(), 1024)}
	size := len(item.Key) + 64
	for i, f := range d.plan.fields {
		if source != nil && target != nil && f.equal(source[i], target[i]) {
			continue
		}
		if len(item.Fields) >= rowSampleFields {
			item.Omitted++
			continue
		}
		field := DatabaseRowField{Column: f.Name}
		cell := func(values []*string) *string {
			if values == nil || values[i] == nil {
				return nil
			}
			value := *values[i]
			if len(value) > 384 {
				field.Clipped = true
				value = rowClip(value, 384)
			}
			size += len(value)
			return &value
		}
		field.Source, field.Target = cell(source), cell(target)
		size += len(field.Column) + 64
		item.Fields = append(item.Fields, field)
	}
	d.sampleBytes[bucket] += size
	if d.sampleBytes[bucket] <= rowSampleBytes {
		d.result.Preview = append(d.result.Preview, item)
	}
}
