package dbnative

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

type rabbitMQAdapter struct {
	*middlewareHTTP
	vhost, path, version, cluster string
}

// A virtual host or queue is always a single escaped path segment. The
// built-in host "/" must travel as "%2F", including through TLS.
func rabbitSegment(name string) (string, error) {
	if name == "" || !middlewareText(name, 255) || strings.Contains(name, `\`) {
		return "", errMiddlewareArgs
	}
	for _, part := range strings.Split(name, "/") {
		if part == "." || part == ".." {
			return "", errMiddlewareArgs
		}
	}
	return url.PathEscape(name), nil
}

func newRabbitMQ(addr string, e agentwire.DatabaseEndpoint, cfg *tls.Config) (adapter, error) {
	if e.Database == "" {
		e.Database = "/"
	}
	if e.User == "" || e.Password == "" || !middlewareText(e.User, 255) || strings.Contains(e.User, ":") {
		return nil, errors.New("请填写 RabbitMQ 管理账号和密码")
	}
	path, err := rabbitSegment(e.Database)
	if err != nil {
		return nil, err
	}
	h, err := newMiddlewareHTTP(addr, cfg)
	if err != nil {
		return nil, err
	}
	h.basic = base64.StdEncoding.EncodeToString([]byte(e.User + ":" + e.Password))
	h.password = e.Password
	return &rabbitMQAdapter{middlewareHTTP: h, vhost: e.Database, path: path}, nil
}

func (r *rabbitMQAdapter) open(ctx context.Context) (p.DBResponse, error) {
	var overview struct {
		Version string `json:"rabbitmq_version"`
		Cluster string `json:"cluster_name"`
	}
	if err := r.read(ctx, "/api/overview", url.Values{"columns": {"rabbitmq_version,cluster_name"}}, &overview); err != nil {
		return p.DBResponse{}, err
	}
	if overview.Version == "" {
		return p.DBResponse{}, errMiddlewareFormat
	}
	if _, err := r.host(ctx, false); err != nil {
		return p.DBResponse{}, err
	}
	r.version, r.cluster = r.safe(overview.Version), r.safe(overview.Cluster)
	out := information("RabbitMQ", r.version, r.vhost)
	out.Metadata.Namespaces = []p.DBNamespace{{Kind: "VHOST", Field: "catalog", Name: r.vhost}}
	out.ReadOnly = true
	return out, nil
}

type rabbitStats struct {
	Publish struct{ Rate middlewareScalar } `json:"publish_details"`
	Deliver struct{ Rate middlewareScalar } `json:"deliver_get_details"`
	Ack     struct{ Rate middlewareScalar } `json:"ack_details"`
}

type rabbitTotals struct {
	Messages middlewareScalar `json:"messages"`
	Ready    middlewareScalar `json:"messages_ready"`
	Unacked  middlewareScalar `json:"messages_unacknowledged"`
	Stats    rabbitStats      `json:"message_stats"`
}

const rabbitCounters = "messages,messages_ready,messages_unacknowledged,message_stats"

func (r *rabbitMQAdapter) host(ctx context.Context, stats bool) (rabbitTotals, error) {
	columns := "name"
	if stats {
		columns += "," + rabbitCounters
	}
	var host struct {
		Name string
		rabbitTotals
	}
	err := r.read(ctx, "/api/vhosts/"+r.path, url.Values{"columns": {columns}}, &host)
	if err == nil && host.Name != r.vhost {
		err = errors.New("无法确认 RabbitMQ 虚拟主机，请检查名称和权限")
	}
	return host.rabbitTotals, err
}

func (r *rabbitMQAdapter) run(ctx context.Context, request p.DBRequest, _ bool) (p.DBResponse, error) {
	var empty p.DBResponse
	q, err := middlewareQuery(request)
	if err != nil || q.Schema != "" || (q.SQL == "queue") != (q.Table != "") {
		return empty, errMiddlewareArgs
	}
	if q.Action == "validate" {
		_, err = r.host(ctx, false)
		return empty, err
	}
	if (q.SQL == "summary" || q.SQL == "queue") && (q.Offset != 0 || q.Search != "") {
		return empty, errMiddlewareArgs
	}
	switch q.SQL {
	case "summary":
		host, err := r.host(ctx, true)
		if err != nil {
			return empty, err
		}
		res := r.result([]string{"虚拟主机", "消息数", "就绪", "未确认", "发布/秒", "投递/秒", "确认/秒", "版本", "集群"},
			[][]any{{r.vhost, host.Messages, host.Ready, host.Unacked, host.Stats.Publish.Rate, host.Stats.Deliver.Rate, host.Stats.Ack.Rate, r.version, r.cluster}}, false)
		if host.Messages == "" {
			res.Message = "该虚拟主机暂未返回消息统计，可能未开启指标收集"
		}
		return res, nil
	case "queues", "queue":
		return r.queues(ctx, q)
	case "exchanges":
		return r.exchanges(ctx, q)
	case "nodes":
		return r.nodes(ctx, q)
	default:
		return empty, errMiddlewareArgs
	}
}

func rabbitPage[T any](ctx context.Context, r *rabbitMQAdapter, kind, columns, search string, page, size int) ([]T, int, error) {
	values := url.Values{"pagination": {"true"}, "page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(size)},
		"columns": {columns}, "use_regex": {"false"}}
	if search != "" {
		values.Set("name", search)
	}
	var result struct {
		Items    middlewareItems[T] `json:"items"`
		Page     int                `json:"page"`
		Filtered *int               `json:"filtered_count"`
		Total    *int               `json:"total_count"`
	}
	if err := r.read(ctx, "/api/"+kind+"/"+r.path, values, &result); err != nil {
		return nil, 0, err
	}
	total := result.Filtered
	if total == nil && search == "" {
		total = result.Total
	}
	if total == nil || result.Items == nil || page != result.Page || len(result.Items) > size {
		return nil, 0, errMiddlewareFormat
	}
	return result.Items, *total, nil
}

func (r *rabbitMQAdapter) queues(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	type queue struct {
		Name, Type, Vhost, State, Node string
		Durable, Consumers, Memory     middlewareScalar
		Bytes                          middlewareScalar `json:"message_bytes"`
		AutoDelete                     middlewareScalar `json:"auto_delete"`
		rabbitTotals
	}
	const fields = "name,vhost,type,state,node,durable,consumers," + rabbitCounters
	columns := []string{"队列", "类型", "状态", "消息数", "就绪", "未确认", "消费者", "发布/秒", "投递/秒", "确认/秒", "持久化", "节点"}
	row := func(v queue) []any {
		return []any{v.Name, v.Type, v.State, v.Messages, v.Ready, v.Unacked, v.Consumers, v.Stats.Publish.Rate, v.Stats.Deliver.Rate, v.Stats.Ack.Rate, v.Durable, v.Node}
	}
	if q.SQL == "queue" {
		segment, err := rabbitSegment(q.Table)
		if err != nil {
			return p.DBResponse{}, err
		}
		var detail queue
		values := url.Values{"columns": {fields + ",memory,message_bytes,auto_delete"}}
		if err = r.read(ctx, "/api/queues/"+r.path+"/"+segment, values, &detail); err != nil {
			return p.DBResponse{}, err
		}
		if detail.Name != q.Table || detail.Vhost != r.vhost {
			return p.DBResponse{}, errMiddlewareFormat
		}
		columns = append(columns, "内存字节", "消息字节", "自动删除")
		return r.result(columns, [][]any{append(row(detail), detail.Memory, detail.Bytes, detail.AutoDelete)}, false), nil
	}
	return r.paged(q, columns, func(page, size int) ([][]any, int, error) {
		items, total, err := rabbitPage[queue](ctx, r, "queues", fields, q.Search, page, size)
		if err != nil {
			return nil, 0, err
		}
		rows := make([][]any, 0, len(items))
		for _, v := range items {
			if v.Vhost != r.vhost || v.Name == "" {
				return nil, 0, errMiddlewareFormat
			}
			rows = append(rows, row(v))
		}
		return rows, total, nil
	})
}

func (r *rabbitMQAdapter) exchanges(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	type exchange struct {
		Name, Type, Vhost string
		Durable, Internal middlewareScalar
		AutoDelete        middlewareScalar `json:"auto_delete"`
	}
	return r.paged(q, []string{"交换器", "类型", "持久化", "自动删除", "内部"}, func(page, size int) ([][]any, int, error) {
		items, total, err := rabbitPage[exchange](ctx, r, "exchanges", "name,vhost,type,durable,auto_delete,internal", q.Search, page, size)
		if err != nil {
			return nil, 0, err
		}
		rows := make([][]any, 0, len(items))
		for _, v := range items {
			if v.Vhost != r.vhost || v.Type == "" {
				return nil, 0, errMiddlewareFormat
			}
			if v.Name == "" {
				v.Name = "（默认交换器）"
			}
			rows = append(rows, []any{v.Name, v.Type, v.Durable, v.AutoDelete, v.Internal})
		}
		return rows, total, nil
	})
}

func (r *rabbitMQAdapter) nodes(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	type node struct {
		Name            string
		Running, Uptime middlewareScalar
		Memory          middlewareScalar `json:"mem_used"`
		MemoryMax       middlewareScalar `json:"mem_limit"`
		MemoryAlarm     middlewareScalar `json:"mem_alarm"`
		DiskFree        middlewareScalar `json:"disk_free"`
		DiskAlarm       middlewareScalar `json:"disk_free_alarm"`
		FDUsed          middlewareScalar `json:"fd_used"`
		FDTotal         middlewareScalar `json:"fd_total"`
	}
	var items middlewareItems[node]
	fields := "name,running,uptime,mem_used,mem_limit,mem_alarm,disk_free,disk_free_alarm,fd_used,fd_total"
	if err := r.read(ctx, "/api/nodes", url.Values{"columns": {fields}}, &items); err != nil {
		return p.DBResponse{}, err
	}
	rows := make([][]any, 0, len(items))
	for _, v := range items {
		if v.Name == "" {
			return p.DBResponse{}, errMiddlewareFormat
		}
		rows = append(rows, []any{v.Name, v.Running, v.Uptime, v.Memory, v.MemoryMax, v.MemoryAlarm, v.DiskFree, v.DiskAlarm, v.FDUsed, v.FDTotal})
	}
	reply := r.filtered(q, []string{"节点", "运行中", "运行毫秒", "内存字节", "内存上限", "内存告警", "磁盘可用字节", "磁盘告警", "已用文件描述符", "文件描述符上限"}, rows)
	reply.Message = "节点指标属于集群，不限于当前虚拟主机"
	return reply, nil
}
