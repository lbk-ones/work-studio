package studio

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

// 同一连接上的并发刷新共享一次采集。只有关联的心跳入库后才算刷新成功。
type metricRefresh struct {
	id   string
	done chan struct{}
	err  error
}

func (g *agentConnections) finishMetricRefresh(session *agentSession, correlation string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if req := session.refresh; req != nil && req.id == correlation {
		session.refresh = nil
		req.err = err
		close(req.done)
	}
}

func (g *agentConnections) refreshMetrics(id string) error {
	g.mu.Lock()
	session := g.sessions[id]
	if session == nil || !session.ready || time.Now().Unix()-session.last.Load() >= 45 {
		g.mu.Unlock()
		return errors.New("节点离线，无法采集实时指标")
	}
	if req := session.refresh; req != nil {
		g.mu.Unlock()
		<-req.done
		return req.err
	}
	req := &metricRefresh{id: p.ID(), done: make(chan struct{})}
	session.refresh = req
	g.mu.Unlock()

	ctx, cancel := context.WithTimeout(session.ctx, 6*time.Second)
	defer cancel()
	if err := agentwire.Send(ctx, session.conn, p.Ping, req.id, p.PingRequest{RefreshHealth: true}); err != nil {
		g.finishMetricRefresh(session, req.id, fmt.Errorf("发送采集请求失败：%w", err))
	}
	select {
	case <-req.done:
	case <-ctx.Done():
		err := errors.New("采集期间节点已断开")
		if ctx.Err() == context.DeadlineExceeded {
			err = errors.New("等待节点上报实时指标超时")
		}
		g.finishMetricRefresh(session, req.id, err)
	}
	return req.err
}

// RefreshAgentMetrics 刷新指定节点。ID 留空时只刷新已启用的在线节点，按节点返回失败原因。
func (s *Studio) RefreshAgentMetrics(id string) (map[string]string, error) {
	failures := make(map[string]string)
	if id != "" {
		if err := s.agents.refreshMetrics(id); err != nil {
			failures[id] = err.Error()
		}
		return failures, nil
	}
	nodes, err := s.Agents()
	if err != nil {
		return nil, err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	slots := make(chan struct{}, 8)
	for _, node := range nodes {
		if node.Management != agentEnabled || node.Connection != "ONLINE" {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := s.agents.refreshMetrics(node.ID); err != nil {
				mu.Lock()
				failures[node.ID] = err.Error()
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return failures, nil
}
