package studio

import (
	"context"
	"encoding/json"
	"log"
	"slices"
	"time"

	p "work-studio/pkg/agentprotocol"

	"github.com/gogf/gf/v2/database/gdb"
)

// 不依赖实时连接。所有来源都使用控制端接收时间（Unix 毫秒），各自定义载荷。
const metricRetention = 48 * time.Hour
const hostMetricKind = "host"

type AgentSample struct {
	At int64 `json:"at"`
	p.Health
}

func insertMetric(tx gdb.TX, kind, target string, at int64, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO metric_sample(kind,target,at,record) VALUES(?,?,?,?)", kind, target, at, string(data))
	return err
}

func (s *Studio) appendMetric(kind, target string, at int64, value any) error {
	return s.db.Transaction(context.Background(), func(_ context.Context, tx gdb.TX) error {
		return insertMetric(tx, kind, target, at, value)
	})
}

func readMetrics[T any](s *Studio, kind, target string, since int64, limit int) ([]T, error) {
	since = max(since, time.Now().Add(-metricRetention).UnixMilli())
	query := s.db.Model("metric_sample").Where("kind=? AND target=? AND at>=?", kind, target, since).Order("at DESC, rowid DESC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	points, err := listJSON[T](query, "record")
	slices.Reverse(points)
	return points, err
}

// 长时间跨度只读取每个时间桶的末次快照。SQLite 单个 MAX 使 rowid 取自
// 对应行，子查询只需要 metric_series 索引，无需解码这段时间的全部 JSON。
func readMetricBuckets[T any](s *Studio, kind, target string, since, bucketMS int64) ([]T, error) {
	if bucketMS <= 0 {
		return readMetrics[T](s, kind, target, since, 0)
	}
	since = max(since, time.Now().Add(-metricRetention).UnixMilli())
	return listJSON[T](s.db.Model("metric_sample").Where(`rowid IN (
		SELECT rowid FROM metric_sample WHERE kind=? AND target=? AND at>=?
		GROUP BY at / ? HAVING MAX(at)
	)`, kind, target, since, bucketMS).Order("at"), "record")
}

func (s *Studio) AgentMonitorHistory(id string, since int64) ([]AgentSample, error) {
	return readMetrics[AgentSample](s, hostMetricKind, id, since, 0)
}

// 启动时和运行中都清理过期指标，即使所有数据源都已删除或离线。
func (s *Studio) maintainMetrics(ctx context.Context) {
	tick := time.NewTicker(15 * time.Minute)
	defer tick.Stop()
	for {
		if err := s.pruneMetrics(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("清理本地监控指标失败: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Studio) pruneMetrics(ctx context.Context, now time.Time) error {
	// 分批释放单连接数据库，避免长时间离线后占用写锁。
	const batch = 1000
	for ctx.Err() == nil {
		res, err := s.db.Exec(ctx, `DELETE FROM metric_sample WHERE rowid IN
			(SELECT rowid FROM metric_sample WHERE at < ? LIMIT ?)`, now.Add(-metricRetention).UnixMilli(), batch)
		if err != nil {
			return err
		}
		if count, err := res.RowsAffected(); err != nil || count < batch {
			return err
		}
	}
	return ctx.Err()
}
