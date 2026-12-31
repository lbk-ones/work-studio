package dbnative

import (
	"context"
	"crypto/tls"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

const nacosAdmin = "/nacos/v3/admin/"

type nacosAdapter struct {
	*middlewareHTTP
	namespace, user string
	expiry          time.Time
}

func newNacos(addr string, e agentwire.DatabaseEndpoint, cfg *tls.Config) (adapter, error) {
	if e.Database == "" {
		e.Database = "public"
	}
	if !middlewareText(e.Database, 256) || !middlewareText(e.User, 256) || (e.User == "") != (e.Password == "") {
		return nil, errors.New("请填写有效的 Nacos 命名空间和完整的账号密码")
	}
	h, err := newMiddlewareHTTP(addr, cfg)
	if err != nil {
		return nil, err
	}
	h.password = e.Password
	return &nacosAdapter{middlewareHTTP: h, namespace: e.Database, user: e.User}, nil
}

type nacosReply[T any] struct {
	Code *int `json:"code"`
	Data *T   `json:"data"`
}

func (r nacosReply[T]) check() error {
	if r.Code == nil {
		return errMiddlewareFormat
	}
	switch *r.Code {
	case 401, 403:
		return errMiddlewareDenied
	case 0, 200:
		if r.Data == nil {
			return errMiddlewareFormat
		}
		return nil
	default:
		return errors.New("Nacos 管理接口未接受请求，请核对权限、命名空间及分组")
	}
}

type nacosState struct {
	Version string           `json:"version"`
	Mode    string           `json:"startup_mode"`
	Auth    middlewareScalar `json:"auth_enabled"`
	Plugin  string           `json:"auth_system_type"`
}

func (n *nacosAdapter) state(ctx context.Context) (nacosState, error) {
	var result struct {
		nacosState
		nacosReply[nacosState]
	}
	if err := n.read(ctx, nacosAdmin+"core/state", nil, &result); err != nil {
		return nacosState{}, err
	}
	state := result.nacosState
	if result.Code != nil {
		if err := result.check(); err != nil {
			return nacosState{}, err
		}
		state = *result.Data
	}
	if !strings.HasPrefix(strings.TrimPrefix(state.Version, "v"), "3.") {
		return nacosState{}, errors.New("请连接 Nacos 3.x 服务端的运维 API 端口，默认 8848")
	}
	return state, nil
}

func (n *nacosAdapter) authenticate(ctx context.Context) error {
	if n.user == "" || n.token != "" && time.Now().Before(n.expiry) {
		return nil
	}
	type credentials struct {
		AccessToken string           `json:"accessToken"`
		TTL         middlewareScalar `json:"tokenTtl"`
	}
	var result struct {
		credentials
		nacosReply[credentials]
	}
	values := url.Values{"username": {n.user}, "password": {n.password}}
	n.token = ""
	if err := n.read(ctx, "/nacos/v3/auth/user/login", values, &result); err != nil {
		return err
	}
	auth := result.credentials
	if result.Code != nil {
		if err := result.check(); err != nil {
			return err
		}
		auth = *result.Data
	}
	if auth.AccessToken == "" || !middlewareText(auth.AccessToken, 16384) {
		return errMiddlewareDenied
	}
	seconds, err := strconv.Atoi(string(auth.TTL))
	if err != nil || seconds <= 0 {
		seconds = 60
	}
	seconds = min(seconds, 86400)
	n.token = auth.AccessToken
	n.expiry = time.Now().Add(time.Duration(seconds-min(30, seconds/5)) * time.Second)
	return nil
}

func (n *nacosAdapter) open(ctx context.Context) (p.DBResponse, error) {
	state, err := n.state(ctx)
	if err != nil {
		return p.DBResponse{}, err
	}
	if n.user == "" && state.Auth == "true" {
		return p.DBResponse{}, errMiddlewareDenied
	}
	if err = n.authenticate(ctx); err != nil {
		return p.DBResponse{}, err
	}
	res := information("Nacos", n.safe(state.Version), n.namespace)
	res.Metadata.Namespaces = []p.DBNamespace{{Kind: "NAMESPACE", Field: "catalog", Name: n.namespace}}
	res.ReadOnly = true
	return res, nil
}

func (n *nacosAdapter) run(ctx context.Context, request p.DBRequest, _ bool) (p.DBResponse, error) {
	var empty p.DBResponse
	q, err := middlewareQuery(request)
	if err != nil {
		return empty, err
	}
	if q.Action == "validate" {
		_, err = n.state(ctx)
		return empty, err
	}
	if (q.SQL == "instances") != (q.Table != "") {
		return empty, errMiddlewareArgs
	}
	switch q.SQL {
	case "summary":
		if q.Schema != "" || q.Search != "" || q.Offset != 0 {
			return empty, errMiddlewareArgs
		}
	case "configs", "services", "instances":
	default:
		return empty, errMiddlewareArgs
	}
	if err = n.authenticate(ctx); err != nil {
		return empty, err
	}
	switch q.SQL {
	case "summary":
		return n.summary(ctx)
	case "configs":
		return n.configs(ctx, q)
	case "services":
		return n.services(ctx, q)
	default:
		return n.instances(ctx, q)
	}
}

type nacosPage[T any] struct {
	Total  *int               `json:"totalCount"`
	Number int                `json:"pageNumber"`
	Items  middlewareItems[T] `json:"pageItems"`
}

func nacosList[T any](ctx context.Context, n *nacosAdapter, path string, values url.Values, page, size int) ([]T, int, error) {
	values.Set("namespaceId", n.namespace)
	values.Set("pageNo", strconv.Itoa(page))
	values.Set("pageSize", strconv.Itoa(size))
	var result nacosReply[nacosPage[T]]
	if err := n.read(ctx, nacosAdmin+path, values, &result); err != nil {
		return nil, 0, err
	}
	if err := result.check(); err != nil {
		return nil, 0, err
	}
	data := result.Data
	if data.Total == nil || *data.Total < 0 || len(data.Items) > size || data.Number != 0 && data.Number != page {
		return nil, 0, errMiddlewareFormat
	}
	return data.Items, *data.Total, nil
}

func (n *nacosAdapter) summary(ctx context.Context) (p.DBResponse, error) {
	state, err := n.state(ctx)
	if err != nil {
		return p.DBResponse{}, err
	}
	// A role may have access only to configuration or only to discovery.
	// Counts use one metadata record and never fetch configuration details.
	counts := make([]any, 2)
	missing := false
	for i, path := range []string{"cs/config/list", "ns/service/list"} {
		_, total, err := nacosList[struct{}](ctx, n, path, url.Values{}, 1, 1)
		if ctx.Err() != nil {
			return p.DBResponse{}, ctx.Err()
		}
		if err == nil {
			counts[i] = total
		} else {
			missing = true
		}
	}
	reply := n.result([]string{"版本", "命名空间", "配置数", "服务数", "启动模式", "鉴权", "鉴权方式"},
		[][]any{{state.Version, n.namespace, counts[0], counts[1], state.Mode, state.Auth, state.Plugin}}, false)
	if missing {
		reply.Message = "部分计数不可用，请检查对应命名空间的读取权限或管理接口状态"
	}
	return reply, nil
}

func nacosTime(value middlewareScalar) any {
	ms, err := strconv.ParseInt(string(value), 10, 64)
	if err != nil || ms <= 0 {
		return nil
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func (n *nacosAdapter) configs(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	type config struct {
		DataID, GroupName, Type, AppName string
		CreateTime, ModifyTime           middlewareScalar
	}
	return n.paged(q, []string{"配置 ID", "分组", "类型", "应用", "创建时间", "修改时间"}, func(page, size int) ([][]any, int, error) {
		values := url.Values{"search": {"blur"}}
		if q.Search != "" {
			values.Set("dataId", "*"+q.Search+"*")
		}
		if q.Schema != "" {
			values.Set("groupName", q.Schema)
		}
		items, total, err := nacosList[config](ctx, n, "cs/config/list", values, page, size)
		if err != nil {
			return nil, 0, err
		}
		rows := make([][]any, 0, len(items))
		for _, v := range items {
			if v.DataID == "" {
				return nil, 0, errMiddlewareFormat
			}
			rows = append(rows, []any{v.DataID, v.GroupName, v.Type, v.AppName, nacosTime(v.CreateTime), nacosTime(v.ModifyTime)})
		}
		return rows, total, nil
	})
}

func (n *nacosAdapter) services(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	type service struct {
		Name, GroupName                                          string
		ClusterCount, IPCount, HealthyInstanceCount, TriggerFlag middlewareScalar
	}
	return n.paged(q, []string{"服务名", "分组", "集群数", "实例数", "健康实例", "保护中"}, func(page, size int) ([][]any, int, error) {
		values := url.Values{"withInstances": {"false"}}
		if q.Search != "" {
			values.Set("serviceNameParam", q.Search)
		}
		if q.Schema != "" {
			values.Set("groupNameParam", q.Schema)
		}
		items, total, err := nacosList[service](ctx, n, "ns/service/list", values, page, size)
		if err != nil {
			return nil, 0, err
		}
		rows := make([][]any, 0, len(items))
		for _, v := range items {
			if v.Name == "" {
				return nil, 0, errMiddlewareFormat
			}
			rows = append(rows, []any{v.Name, v.GroupName, v.ClusterCount, v.IPCount, v.HealthyInstanceCount, v.TriggerFlag})
		}
		return rows, total, nil
	})
}

func (n *nacosAdapter) instances(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	type instance struct {
		IP, ClusterName                           string
		Port, Healthy, Enabled, Ephemeral, Weight middlewareScalar
	}
	if q.Schema == "" {
		q.Schema = "DEFAULT_GROUP"
	}
	values := url.Values{"namespaceId": {n.namespace}, "serviceName": {q.Table}, "groupName": {q.Schema}, "healthyOnly": {"false"}}
	var result nacosReply[middlewareItems[instance]]
	if err := n.read(ctx, nacosAdmin+"ns/instance/list", values, &result); err != nil {
		return p.DBResponse{}, err
	}
	if err := result.check(); err != nil {
		return p.DBResponse{}, err
	}
	rows := make([][]any, 0, len(*result.Data))
	for _, v := range *result.Data {
		if v.IP == "" {
			return p.DBResponse{}, errMiddlewareFormat
		}
		rows = append(rows, []any{v.IP, v.Port, v.ClusterName, v.Healthy, v.Enabled, v.Ephemeral, v.Weight})
	}
	return n.filtered(q, []string{"IP", "端口", "集群", "健康", "启用", "临时", "权重"}, rows), nil
}
