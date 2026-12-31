package dbnative

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kmsg"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

var kafkaTopicName = regexp.MustCompile("^[A-Za-z0-9._-]{1,249}$")
var kafkaFormatter = kmsg.NewRequestFormatter(kmsg.FormatterClientID("work-studio"))

type kafkaAdapter struct {
	mqWire
	user, password string
	versions       []kmsg.ApiVersionsResponseApiKey
	throttledUntil time.Time
}

func newKafka(addr string, e agentwire.DatabaseEndpoint, cfg *tls.Config, checkTarget func(string, int) error) (adapter, error) {
	if e.User != "" || e.Password != "" {
		if cfg == nil || cfg.InsecureSkipVerify {
			return nil, errors.New("Kafka SASL/PLAIN 账号密码要求启用并验证 TLS")
		}
		if e.User == "" || e.Password == "" || len(e.User) > 1024 || len(e.Password) > 8192 || strings.ContainsRune(e.User, 0) || strings.ContainsRune(e.Password, 0) {
			return nil, errors.New("Kafka SASL/PLAIN 用户名或密码无效")
		}
	}
	return &kafkaAdapter{mqWire: mqWire{address: addr, tlsConfig: cfg, checkTarget: checkTarget}, user: e.User, password: e.Password}, nil
}

func (k *kafkaAdapter) open(ctx context.Context) (p.DBResponse, error) {
	return k.run(ctx, p.DBRequest{Action: "validate"}, true)
}

func (k *kafkaAdapter) version(key, lo, hi int16) (int16, error) {
	for _, spec := range k.versions {
		if spec.ApiKey == key {
			if v := min(spec.MaxVersion, hi); v >= max(spec.MinVersion, lo) {
				return v, nil
			}
			break
		}
	}
	return 0, fmt.Errorf("Kafka Broker 不支持所需 API %d（v%d 至 v%d）", key, lo, hi)
}

// Use only the schema codec. No Kafka client discovery, coordinator lookup,
// fetch, join, offset commits or automatic topic creation can run in the background.
func (k *kafkaAdapter) rpc(conn net.Conn, req kmsg.Request, res kmsg.Response) error {
	var limit int
	switch req.(type) {
	case *kmsg.ApiVersionsRequest, *kmsg.SASLHandshakeRequest, *kmsg.SASLAuthenticateRequest:
		limit = 64 << 10
	case *kmsg.MetadataRequest:
		limit = 4 << 20
	case *kmsg.ListGroupsRequest:
		limit = 1 << 20
	default:
		return unsupported
	}
	id := k.nextID()
	msg := kafkaFormatter.AppendRequest(nil, req, id)
	if req.Key() == 36 {
		defer clear(msg)
	}
	data, err := mqFrame(conn, msg, limit)
	if err != nil {
		return err
	}
	if binary.BigEndian.Uint32(data) != uint32(id) {
		return errors.New("Kafka 响应编号不匹配")
	}
	body := data[4:]
	// Only ListGroups v3+ has a flexible response header in our version
	// ranges. There are currently no defined response header tags.
	if req.IsFlexible() {
		if len(body) == 0 || body[0] != 0 {
			return errors.New("Kafka 响应头包含不支持的标签")
		}
		body = body[1:]
	}
	res.SetVersion(req.GetVersion())
	if err = res.ReadFrom(body); err != nil {
		return errors.New("Kafka 响应格式无效")
	}
	if t, ok := res.(kmsg.ThrottleResponse); ok {
		if ms, after := t.Throttle(); after && ms > 0 {
			k.throttledUntil = time.Now().Add(time.Duration(ms) * time.Millisecond)
		}
	}
	return nil
}

func (k *kafkaAdapter) negotiate(conn net.Conn) error {
	var versions kmsg.ApiVersionsResponse
	if err := k.rpc(conn, &kmsg.ApiVersionsRequest{}, &versions); err != nil {
		return err
	}
	if versions.ErrorCode != 0 {
		return fmt.Errorf("Kafka API 协商失败（%d）", versions.ErrorCode)
	}
	k.versions = versions.ApiKeys
	// Older Metadata versions cannot explicitly disable auto-creation.
	if _, err := k.version(3, 4, 7); err != nil {
		return err
	}
	if k.user == "" {
		return nil
	}
	if _, err := k.version(17, 1, 1); err != nil {
		return err
	}
	v, err := k.version(36, 0, 1)
	if err != nil {
		return err
	}
	var handshake kmsg.SASLHandshakeResponse
	if err = k.rpc(conn, &kmsg.SASLHandshakeRequest{Version: 1, Mechanism: "PLAIN"}, &handshake); err != nil {
		return err
	}
	if handshake.ErrorCode != 0 {
		return fmt.Errorf("Kafka SASL/PLAIN 握手失败（%d）", handshake.ErrorCode)
	}
	secret := make([]byte, 1, len(k.user)+len(k.password)+2)
	secret = append(secret, k.user...)
	secret = append(secret, 0)
	secret = append(secret, k.password...)
	defer clear(secret)
	var auth kmsg.SASLAuthenticateResponse
	err = k.rpc(conn, &kmsg.SASLAuthenticateRequest{Version: v, SASLAuthBytes: secret}, &auth)
	if err != nil {
		return err
	}
	if auth.ErrorCode != 0 || len(auth.SASLAuthBytes) > 0 {
		// Never echo arbitrary SASL challenge data, error text or credentials.
		return fmt.Errorf("Kafka SASL/PLAIN 认证失败（%d）", auth.ErrorCode)
	}
	return nil
}

func (k *kafkaAdapter) run(ctx context.Context, q p.DBRequest, _ bool) (p.DBResponse, error) {
	if err := mqOperation(q, true); err != nil {
		return p.DBResponse{}, err
	}
	if remaining := time.Until(k.throttledUntil); remaining > 0 {
		return p.DBResponse{}, fmt.Errorf("Kafka Broker 正在限流，请在 %d 毫秒后重试", remaining.Milliseconds()+1)
	}
	var meta kmsg.MetadataResponse
	var groups kmsg.ListGroupsResponse
	err := k.exchange(ctx, func(conn net.Conn, fresh bool) error {
		if fresh {
			if err := k.negotiate(conn); err != nil {
				return err
			}
		}
		if q.SQL == "groups" {
			v, err := k.version(16, 0, 5)
			if err != nil {
				return err
			}
			return k.rpc(conn, &kmsg.ListGroupsRequest{Version: v}, &groups)
		}
		v, err := k.version(3, 4, 7)
		if err != nil {
			return err
		}
		req := kmsg.MetadataRequest{Version: v, AllowAutoTopicCreation: false}
		switch q.SQL {
		case "topics":
			req.Topics = nil // all visible topics
		case "topic":
			req.Topics = []kmsg.MetadataRequestTopic{{Topic: &q.Table}}
		default:
			req.Topics = []kmsg.MetadataRequestTopic{} // no topics
		}
		return k.rpc(conn, &req, &meta)
	})
	if err != nil {
		return p.DBResponse{}, err
	}
	if q.Action == "validate" {
		return mqInfo("Apache Kafka", fmt.Sprintf("Metadata v%d", meta.Version)), nil
	}
	if q.SQL == "groups" {
		return k.groups(ctx, q, groups)
	}
	return k.metadata(ctx, q, meta)
}

func (k *kafkaAdapter) groups(ctx context.Context, q p.DBRequest, r kmsg.ListGroupsResponse) (p.DBResponse, error) {
	if r.ErrorCode != 0 {
		return p.DBResponse{}, fmt.Errorf("Kafka 查询当前 Broker 消费组失败（%d）", r.ErrorCode)
	}
	slices.SortFunc(r.Groups, func(a, b kmsg.ListGroupsResponseGroup) int { return cmp.Compare(a.Group, b.Group) })
	res, err := mqPage(ctx, q, []string{"group", "protocol", "state", "type"}, r.Groups, func(g kmsg.ListGroupsResponseGroup) []any {
		return []any{g.Group, g.ProtocolType, g.GroupState, g.GroupType}
	})
	res.Message = "仅显示当前 Broker 可见的消费组，未查询其他协调器"
	if r.Version < 5 {
		res.Message += "。此协议版本未提供部分状态或类型字段"
	}
	return res, err
}

func kafkaText(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func (k *kafkaAdapter) metadata(ctx context.Context, q p.DBRequest, r kmsg.MetadataResponse) (p.DBResponse, error) {
	switch q.SQL {
	case "summary":
		mode := "PLAINTEXT"
		if k.user != "" {
			mode = "SASL/PLAIN + TLS"
		} else if k.tlsConfig != nil {
			mode = "TLS"
		}
		return mqPage(ctx, q, []string{"endpoint", "clusterId", "controllerId", "brokers", "metadataVersion", "transport"}, []int{0}, func(int) []any {
			return []any{k.address, kafkaText(r.ClusterID), r.ControllerID, len(r.Brokers), r.Version, mode}
		})
	case "brokers":
		slices.SortFunc(r.Brokers, func(a, b kmsg.MetadataResponseBroker) int { return cmp.Compare(a.NodeID, b.NodeID) })
		return mqPage(ctx, q, []string{"brokerId", "host", "port", "rack", "controller"}, r.Brokers, func(b kmsg.MetadataResponseBroker) []any {
			return []any{b.NodeID, b.Host, b.Port, kafkaText(b.Rack), b.NodeID == r.ControllerID}
		})
	case "topics":
		return mqTopics(ctx, q, []string{"topic", "partitions", "underReplicated", "unavailable", "internal", "errorCode"}, r.Topics, func(t kmsg.MetadataResponseTopic) string {
			if t.Topic == nil {
				return ""
			}
			return *t.Topic
		}, func(t kmsg.MetadataResponseTopic) []any {
			under, unavailable := 0, 0
			for _, part := range t.Partitions {
				if len(part.ISR) < len(part.Replicas) {
					under++
				}
				if part.Leader < 0 || part.ErrorCode != 0 {
					unavailable++
				}
			}
			return []any{*t.Topic, len(t.Partitions), under, unavailable, t.IsInternal, t.ErrorCode}
		})
	case "topic":
		if len(r.Topics) != 1 || r.Topics[0].Topic == nil || *r.Topics[0].Topic != q.Table {
			return p.DBResponse{}, errors.New("Kafka 未返回所选主题的准确元数据")
		}
		t := r.Topics[0]
		if t.ErrorCode != 0 {
			return p.DBResponse{}, fmt.Errorf("Kafka 主题不可用或无权限（%d）", t.ErrorCode)
		}
		slices.SortFunc(t.Partitions, func(a, b kmsg.MetadataResponseTopicPartition) int { return cmp.Compare(a.Partition, b.Partition) })
		return mqPage(ctx, q, []string{"partition", "leader", "leaderEpoch", "replicas", "isr", "offlineReplicas", "errorCode"}, t.Partitions, func(part kmsg.MetadataResponseTopicPartition) []any {
			var epoch, offline any
			if r.Version >= 7 {
				epoch = part.LeaderEpoch
			}
			if r.Version >= 5 {
				offline = kafkaBrokerIDs(part.OfflineReplicas)
			}
			return []any{part.Partition, part.Leader, epoch, kafkaBrokerIDs(part.Replicas), kafkaBrokerIDs(part.ISR), offline, part.ErrorCode}
		})
	}
	return p.DBResponse{}, unsupported
}

// Empty arrays are distinct from a field not provided by this API version.
func kafkaBrokerIDs(ids []int32) []int32 {
	if ids == nil {
		return []int32{}
	}
	return ids
}
