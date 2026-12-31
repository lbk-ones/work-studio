package studio

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"work-studio/internal/agentruntime"
	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

const redisSampleInterval = 5 * time.Second

type RedisSample struct {
	Time  int64               `json:"time"`
	Nodes []map[string]string `json:"nodes"`
}

type RedisMonitorResult struct {
	Samples []RedisSample `json:"samples"`
	Problem string        `json:"problem"`
}

// Monitoring belongs to the desktop lifetime. Nothing here depends on a
// WebView, a database tab or the lifetime of a user's command session.
type redisMonitor struct {
	ctx     context.Context
	cancel  context.CancelFunc
	jobs    sync.WaitGroup
	slots   chan struct{}
	manual  chan struct{}
	mu      sync.Mutex
	targets map[string]*redisProbe
}

type redisProbe struct {
	running chan struct{}
	promote chan struct{}
	problem string
	retryAt time.Time
	delay   time.Duration
}

func (s *Studio) startRedisMonitor() {
	ctx, cancel := context.WithCancel(context.Background())
	m := &redisMonitor{ctx: ctx, cancel: cancel, slots: make(chan struct{}, 3), manual: make(chan struct{}, 1), targets: make(map[string]*redisProbe)}
	s.redisMonitor = m
	s.scanRedisProfiles()
	m.jobs.Go(func() {
		tick := time.NewTicker(redisSampleInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.scanRedisProfiles()
			}
		}
	})
}

func (s *Studio) stopRedisMonitor() {
	m := s.redisMonitor
	if m == nil {
		return
	}
	m.mu.Lock()
	m.cancel()
	m.mu.Unlock()
	m.jobs.Wait()
}

// passwordKey includes the profile ID and endpoint but no credentials.
// Renaming a profile keeps its history; changing the destination isolates it.
func redisMetricTarget(profile DatabaseProfile, binding string) string {
	return secretHash(profile.passwordKey(binding))
}

func (s *Studio) redisMetricTarget(profile DatabaseProfile) (string, error) {
	if profile.AgentID == agentruntime.LocalDatabaseID {
		return redisMetricTarget(profile, agentruntime.LocalDatabaseID), nil
	}
	node, err := readJSON[AgentNode](s.db.Model("agent_node").Where("id", profile.AgentID), "record")
	if err != nil || node.Management == agentRevoked {
		return "", errors.New("Redis 连接的 Agent 已移除")
	}
	return redisMetricTarget(profile, databaseBinding(node)), nil
}

func (s *Studio) scanRedisProfiles() {
	profiles, err := listJSON[DatabaseProfile](s.db.Model(databaseProfiles).Where("json_extract(record,'$.engine') IN ('redis','valkey')"), "record")
	if err != nil {
		log.Printf("读取 Redis 监控连接失败: %v", err)
		return
	}
	active := make(map[string]bool, len(profiles))
	for _, profile := range profiles {
		target, err := s.redisMetricTarget(profile)
		if err != nil {
			continue
		}
		active[target] = true
		s.scheduleRedisProbe(profile, target, false)
	}
	m := s.redisMonitor
	m.mu.Lock()
	defer m.mu.Unlock()
	for target, probe := range m.targets {
		if !active[target] && probe.running == nil {
			delete(m.targets, target)
		}
	}
}

// The refresh button bypasses the retry delay, joining an in-flight request
// for this exact target. The scheduler never queues duplicate work.
func (s *Studio) scheduleRedisProbe(profile DatabaseProfile, target string, refresh bool) <-chan struct{} {
	m := s.redisMonitor
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		return m.ctx.Done()
	}
	probe := m.targets[target]
	if probe == nil {
		probe = &redisProbe{}
		m.targets[target] = probe
	}
	if probe.running == nil && !refresh && profile.AgentID != agentruntime.LocalDatabaseID && !s.agents.online(profile.AgentID) {
		*probe = redisProbe{problem: "Agent 离线，请检查节点连接"}
		return nil
	}
	if probe.running != nil {
		if refresh && probe.promote != nil {
			close(probe.promote)
			probe.promote = nil
		}
		return probe.running
	}
	if !refresh && time.Now().Before(probe.retryAt) {
		return nil
	}
	done := make(chan struct{})
	probe.running = done
	// A manual refresh can promote a queued sample past slow/offline profiles.
	promote := make(chan struct{})
	if refresh {
		close(promote)
	} else {
		probe.promote = promote
	}
	m.jobs.Go(func() {
		defer close(done)
		select {
		case m.slots <- struct{}{}:
			defer func() { <-m.slots }()
		case <-promote:
			select {
			case m.manual <- struct{}{}:
				defer func() { <-m.manual }()
			case <-m.ctx.Done():
				return
			}
		case <-m.ctx.Done():
			return
		}
		err := s.sampleRedis(profile, target)
		m.mu.Lock()
		defer m.mu.Unlock()
		previous := probe.delay
		*probe = redisProbe{}
		if err != nil {
			probe.problem = err.Error()
			probe.delay = min(time.Minute, max(redisSampleInterval, previous*2))
			probe.retryAt = time.Now().Add(probe.delay)
		}
	})
	return done
}

func (s *Studio) sampleRedis(profile DatabaseProfile, target string) error {
	ctx, cancel := context.WithTimeout(s.redisMonitor.ctx, 10*time.Second)
	defer cancel()
	response, err := s.redisInfo(ctx, profile, target)
	if err != nil {
		return err
	}
	sample, err := redisSample(response)
	if err != nil {
		return err
	}
	return s.appendMetric("redis", target, sample.Time, sample)
}

func (g *agentConnections) idleRedisSession(profile DatabaseProfile) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	link := g.sessions[profile.AgentID]
	if profile.AgentID == agentruntime.LocalDatabaseID {
		link = g.localDB
	}
	if link == nil {
		return "", nil
	}
	if link.dbPolicy != nil && !link.dbPolicy.RedisMonitor {
		if len(link.databases) >= link.dbPolicy.MaxSessions && len(link.databases) != 0 {
			return "", errors.New("Agent 数据库连接已满，请升级 Agent 以复用空闲 Redis 连接")
		}
		return "", nil
	}
	for id, session := range link.databases {
		if session.profileID == profile.ID && !session.background && !session.closing && session.transfer == nil && len(session.active) == 0 {
			return id, nil
		}
	}
	return "", nil
}

func (s *Studio) redisInfo(ctx context.Context, profile DatabaseProfile, target string) (p.DBResponse, error) {
	session, err := s.agents.idleRedisSession(profile)
	if err != nil {
		return p.DBResponse{}, err
	}
	if session != "" {
		current, err := readJSON[DatabaseProfile](s.db.Model(databaseProfiles).Where("id", profile.ID), "record")
		if err != nil {
			return p.DBResponse{}, err
		}
		if key, err := s.redisMetricTarget(current); err != nil || key != target {
			return p.DBResponse{}, errors.New("Redis 连接已变更")
		}
		result, err := s.DatabaseRun(ctx, session, p.DBRequest{Action: "redisMonitor", Timeout: 2})
		// The user may have released the physical connection but kept the
		// workspace open. Leave it parked and use our own slot below.
		if !result.Lost {
			return result, err
		}
	}
	input := DatabaseSettings{Profile: DatabaseProfile{ID: profile.ID}}
	connection, err := s.databaseConnect(ctx, input, databaseConnectOptions{monitorTarget: target})
	if err != nil {
		return p.DBResponse{}, err
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = s.DatabaseClose(closeCtx, connection.SessionID)
	}()
	return s.DatabaseRun(ctx, connection.SessionID, p.DBRequest{
		Action: "nativeRead", SQL: "INFO", ObjectType: "REDIS MONITOR", Limit: p.DatabasePageLimit, Timeout: 8,
	})
}

func redisSample(response p.DBResponse) (RedisSample, error) {
	var sample RedisSample
	if response.Truncated || response.More {
		return sample, errors.New("监控数据不完整，请检查集群规模和 Agent 版本")
	}
	missing := errors.New("未获取到监控数据，请检查 INFO 权限并确认 Agent 已升级")
	if len(response.Rows) == 0 {
		return sample, missing
	}
	sample.Time = time.Now().UnixMilli()
	for _, row := range response.Rows {
		node := make(map[string]string)
		for i, col := range response.Columns {
			if i >= len(row) || row[i] == nil {
				continue
			}
			// Never store arbitrary Redis INFO properties or result metadata.
			switch col.Name {
			case "node", "redis_version", "uptime_in_seconds", "role", "connected_clients", "blocked_clients", "used_memory", "maxmemory",
				"instantaneous_ops_per_sec", "keyspace_hits", "keyspace_misses", "evicted_keys", "instantaneous_input_kbps", "instantaneous_output_kbps",
				"connected_slaves", "keys", "expires":
				node[col.Name] = *row[i]
			}
		}
		if node["node"] == "" || node["used_memory"] == "" {
			return RedisSample{}, missing
		}
		sample.Nodes = append(sample.Nodes, node)
	}
	return sample, nil
}

func (s *Studio) RedisMonitorHistory(ctx context.Context, id string, minutes int, since int64, refresh bool) (RedisMonitorResult, error) {
	var result RedisMonitorResult
	if !p.ValidID(id) || minutes < 1 || minutes > 48*60 {
		return result, errors.New("无效的 Redis 连接或监控时间范围")
	}
	profile, err := readJSON[DatabaseProfile](s.db.Model(databaseProfiles).Where("id", id), "record")
	if err != nil || dbdrivers.ClientEngine(profile.Engine) != "redis" {
		return result, errors.New("Redis 连接不存在")
	}
	target, err := s.redisMetricTarget(profile)
	if err != nil {
		return result, err
	}
	if refresh {
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		done := s.scheduleRedisProbe(profile, target, true)
		select {
		case <-done:
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
	m := s.redisMonitor
	m.mu.Lock()
	if probe := m.targets[target]; probe != nil {
		result.Problem = probe.problem
	}
	m.mu.Unlock()
	window := time.Duration(minutes) * time.Minute
	since = max(since, time.Now().Add(-window).UnixMilli())
	var bucket int64
	if window > time.Hour {
		bucket = window.Milliseconds() / 720
	}
	result.Samples, err = readMetricBuckets[RedisSample](s, "redis", target, since, bucket)
	return result, err
}
