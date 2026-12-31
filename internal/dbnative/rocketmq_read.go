package dbnative

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

const (
	rocketTopicRoute  = 105
	rocketClusterInfo = 106
	rocketTopics      = 206
)

type rocketBroker struct {
	Cluster, BrokerName, ZoneName string
	BrokerAddrs                   map[int64]string
}
type rocketQueue struct {
	BrokerName                                        string
	ReadQueueNums, WriteQueueNums, Perm, TopicSysFlag int
}
type rocketBody struct {
	BrokerAddrTable  map[string]rocketBroker
	ClusterAddrTable map[string][]string
	TopicList        []string
	QueueDatas       []rocketQueue
	BrokerDatas      []rocketBroker
}

func (r *rocketMQAdapter) open(ctx context.Context) (p.DBResponse, error) {
	return r.run(ctx, p.DBRequest{Action: "validate"}, true)
}

func (r *rocketMQAdapter) run(ctx context.Context, q p.DBRequest, _ bool) (p.DBResponse, error) {
	if err := mqOperation(q, false); err != nil {
		return p.DBResponse{}, err
	}
	requestCode := rocketClusterInfo
	fields := map[string]string{}
	switch q.SQL {
	case "topic":
		requestCode = rocketTopicRoute
		fields["topic"] = q.Table
		fields["acceptStandardJsonOnly"] = "true"
	case "topics":
		requestCode = rocketTopics
	}
	id := r.nextID()
	header, err := json.Marshal(map[string]any{"code": requestCode, "language": "GO", "version": 0, "opaque": id, "flag": 0, "extFields": fields, "serializeTypeCurrentRPC": "JSON"})
	if err != nil {
		return p.DBResponse{}, err
	}
	request := binary.BigEndian.AppendUint32(nil, uint32(len(header)+4))
	request = binary.BigEndian.AppendUint32(request, uint32(len(header)))
	request = append(request, header...)
	var response []byte
	err = r.exchange(ctx, func(conn net.Conn, _ bool) error {
		frame, err := mqFrame(conn, request, 4<<20)
		if err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(frame)
		if n == 0 || n > 64<<10 || int(n) > len(frame)-4 {
			return errors.New("RocketMQ 响应头无效，要求 NameServer 使用 JSON 编码")
		}
		var h struct {
			Code   *int
			Opaque int32
			Flag   int
		}
		if err = json.Unmarshal(frame[4:4+n], &h); err != nil || h.Code == nil || h.Opaque != id || h.Flag&1 == 0 {
			return errors.New("RocketMQ 响应编号或头部无效")
		}
		if *h.Code != 0 {
			return fmt.Errorf("RocketMQ NameServer 请求 %d 失败（%d）", requestCode, *h.Code)
		}
		response = frame[4+n:]
		return nil
	})
	if err != nil {
		return p.DBResponse{}, err
	}
	var body rocketBody
	response, err = rocketJSON(response)
	if err != nil {
		return p.DBResponse{}, err
	}
	if err := json.Unmarshal(response, &body); err != nil {
		return p.DBResponse{}, errors.New("RocketMQ 元数据格式无效")
	}
	switch requestCode {
	case rocketTopics:
		if body.TopicList == nil {
			return p.DBResponse{}, errors.New("RocketMQ 未返回主题列表")
		}
		return mqTopics(ctx, q, []string{"topic"}, body.TopicList, func(name string) string { return name }, func(name string) []any { return []any{name} })
	case rocketTopicRoute:
		if body.QueueDatas == nil {
			return p.DBResponse{}, errors.New("RocketMQ 未返回主题路由")
		}
		brokers := make(map[string]rocketBroker, len(body.BrokerDatas))
		for _, b := range body.BrokerDatas {
			brokers[b.BrokerName] = b
		}
		slices.SortFunc(body.QueueDatas, func(a, b rocketQueue) int { return cmp.Compare(a.BrokerName, b.BrokerName) })
		return mqPage(ctx, q, []string{"broker", "cluster", "readQueues", "writeQueues", "readable", "writable", "perm", "topicSysFlag", "masterAddress"}, body.QueueDatas, func(d rocketQueue) []any {
			b := brokers[d.BrokerName]
			return []any{d.BrokerName, b.Cluster, d.ReadQueueNums, d.WriteQueueNums, d.Perm&4 != 0, d.Perm&2 != 0, d.Perm, d.TopicSysFlag, b.BrokerAddrs[0]}
		})
	}
	if body.BrokerAddrTable == nil || body.ClusterAddrTable == nil {
		return p.DBResponse{}, errors.New("RocketMQ 未返回有效的集群信息")
	}
	if q.Action == "validate" {
		return mqInfo("Apache RocketMQ", "NameServer"), nil
	}
	if q.SQL == "summary" {
		count := 0
		for _, b := range body.BrokerAddrTable {
			count += len(b.BrokerAddrs)
		}
		return mqPage(ctx, q, []string{"nameServer", "clusters", "brokers", "nodes", "tls"}, []int{0}, func(int) []any {
			return []any{r.address, len(body.ClusterAddrTable), len(body.BrokerAddrTable), count, r.tlsConfig != nil}
		})
	}
	type node struct {
		cluster, name, zone, address string
		id                           int64
	}
	var nodes []node
	for name, b := range body.BrokerAddrTable {
		for id, addr := range b.BrokerAddrs {
			nodes = append(nodes, node{b.Cluster, name, b.ZoneName, addr, id})
		}
	}
	slices.SortFunc(nodes, func(a, b node) int {
		return cmp.Or(cmp.Compare(a.cluster, b.cluster), cmp.Compare(a.name, b.name), cmp.Compare(a.id, b.id))
	})
	return mqPage(ctx, q, []string{"broker", "cluster", "brokerId", "address", "zone"}, nodes, func(n node) []any {
		return []any{n.name, n.cluster, n.id, n.address, n.zone}
	})
}

// Older NameServers use FastJSON's unquoted decimal broker IDs even inside
// cluster info. Repair only bare decimal keys, never text inside a string.
// Also bound the count of decoded objects/entries before allocating slices.
func rocketJSON(data []byte) ([]byte, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("RocketMQ 元数据不是有效 UTF-8")
	}
	var out []byte
	start, entries, depth := 0, 0, 0
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '"':
			begin := i
			for i++; i < len(data); i++ {
				if data[i] == '\\' {
					i++
					continue
				}
				if data[i] == '"' {
					break
				}
			}
			if i-begin > 4096 {
				return nil, errors.New("RocketMQ 元数据字段过长")
			}
		case '}', ']':
			depth--
		case '{', '[', ',':
			if data[i] != ',' {
				depth++
			}
			entries++
			if entries > 150000 || depth > 32 {
				return nil, errors.New("RocketMQ 元数据条目或层级超过上限")
			}
			if data[i] == '[' {
				continue
			}
			j := i + 1
			for j < len(data) && (data[j] == ' ' || data[j] == '\t' || data[j] == '\n' || data[j] == '\r') {
				j++
			}
			end := j
			for end < len(data) && data[end] >= '0' && data[end] <= '9' {
				end++
			}
			if end == j || end == len(data) || data[end] != ':' {
				continue
			}
			if out == nil {
				out = make([]byte, 0, len(data)+64)
			}
			out = append(out, data[start:j]...)
			out = append(out, '"')
			out = append(out, data[j:end]...)
			out = append(out, '"')
			start = end
			i = end
		}
	}
	if out == nil {
		return data, nil
	}
	return append(out, data[start:]...), nil
}
