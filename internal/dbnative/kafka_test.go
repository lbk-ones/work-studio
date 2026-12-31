package dbnative

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kmsg"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func kafkaReply(expected kmsg.Request, reply kmsg.Response) mqReply {
	return func(req []byte) ([]byte, error) {
		if len(req) < 10 {
			return nil, errors.New("invalid Kafka request")
		}
		id := int32(binary.BigEndian.Uint32(req[4:]))
		if !bytes.Equal(req, kafkaFormatter.AppendRequest(nil, expected, id)[4:]) {
			// Never log SASL payloads.
			return nil, fmt.Errorf("expected API %d version %d", expected.Key(), expected.GetVersion())
		}
		if expected.Key() == 3 && (expected.GetVersion() < 4 || req[len(req)-1] != 0) {
			return nil, errors.New("topic auto-creation not disabled")
		}
		frame := binary.BigEndian.AppendUint32(nil, uint32(id))
		if expected.IsFlexible() {
			frame = append(frame, 0)
		}
		reply.SetVersion(expected.GetVersion())
		return reply.AppendTo(frame), nil
	}
}

func kafkaVersions(maxMetadata int16) mqReply {
	return kafkaReply(&kmsg.ApiVersionsRequest{}, &kmsg.ApiVersionsResponse{ApiKeys: []kmsg.ApiVersionsResponseApiKey{
		{ApiKey: 3, MaxVersion: maxMetadata}, {ApiKey: 16, MaxVersion: 5}, {ApiKey: 17, MaxVersion: 1}, {ApiKey: 36, MaxVersion: 2},
	}})
}

func TestKafkaMetadataAndGroups(t *testing.T) {
	noTopics := &kmsg.MetadataRequest{Version: 7, Topics: []kmsg.MetadataRequestTopic{}}
	broker := kmsg.MetadataResponseBroker{NodeID: 5, Host: "advertised.invalid", Port: 9092, Rack: kmsg.StringPtr("rack-a")}
	base := &kmsg.MetadataResponse{ClusterID: kmsg.StringPtr("example-cluster"), ControllerID: 5, Brokers: []kmsg.MetadataResponseBroker{broker}}
	part := kmsg.MetadataResponseTopicPartition{Partition: 4, Leader: 5, LeaderEpoch: 3, Replicas: []int32{5, 6}, ISR: []int32{5}, OfflineReplicas: []int32{6}}
	topic := kmsg.MetadataResponseTopic{Topic: kmsg.StringPtr("orders"), Partitions: []kmsg.MetadataResponseTopicPartition{part, {Partition: 1, Leader: -1, ErrorCode: 5}}}
	detail := &kmsg.MetadataRequest{Version: 7, Topics: []kmsg.MetadataRequestTopic{{Topic: topic.Topic}}}
	addr, cfg, check := mqPeer(t, false,
		kafkaVersions(12),
		kafkaReply(noTopics, base),
		kafkaReply(noTopics, base),
		kafkaReply(noTopics, base),
		kafkaReply(&kmsg.MetadataRequest{Version: 7}, &kmsg.MetadataResponse{Topics: []kmsg.MetadataResponseTopic{
			{Topic: kmsg.StringPtr("stock")}, topic, {Topic: kmsg.StringPtr("orders-2")},
		}}),
		kafkaReply(detail, &kmsg.MetadataResponse{Topics: []kmsg.MetadataResponseTopic{topic}}),
		kafkaReply(&kmsg.ListGroupsRequest{Version: 5}, &kmsg.ListGroupsResponse{Groups: []kmsg.ListGroupsResponseGroup{
			{Group: "group-b", ProtocolType: "consumer", GroupState: "Stable", GroupType: "Classic"}, {Group: "group-a"},
		}}),
	)
	a, err := newKafka(addr, agentwire.DatabaseEndpoint{}, cfg, check)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if r, err := a.open(t.Context()); err != nil || !r.ReadOnly || r.Product != "Apache Kafka" {
		t.Fatalf("open %v, %v", r, err)
	}
	read := func(q p.DBRequest) p.DBResponse {
		t.Helper()
		q.Action = "nativeRead"
		q.Limit = 1
		r, err := a.run(t.Context(), q, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Rows) != 1 || r.Truncated || !r.ReadOnly {
			t.Fatal("unexpected page")
		}
		return r
	}
	if r := read(p.DBRequest{SQL: "summary"}); mqCell(r, 0, 1) != "example-cluster" || mqCell(r, 0, 3) != "1" {
		t.Fatal("missing cluster metadata")
	}
	if r := read(p.DBRequest{SQL: "brokers"}); mqCell(r, 0, 3) != "rack-a" || mqCell(r, 0, 4) != "true" {
		t.Fatal("missing broker metadata")
	}
	if r := read(p.DBRequest{SQL: "topics", Search: "ORDER"}); mqCell(r, 0, 0) != "orders" || mqCell(r, 0, 2) != "1" || mqCell(r, 0, 3) != "1" || !r.More {
		t.Fatal("expected under-replicated and unavailable partitions")
	}
	if r := read(p.DBRequest{SQL: "topic", Table: "orders", Offset: 1}); mqCell(r, 0, 0) != "4" || mqCell(r, 0, 3) != "[5,6]" || mqCell(r, 0, 5) != "[6]" || r.More {
		t.Fatal("partition ordering or replica details wrong")
	}
	if r := read(p.DBRequest{SQL: "groups", Search: "stable"}); mqCell(r, 0, 0) != "group-b" || !strings.Contains(r.Message, "Broker") {
		t.Fatal("missing group scope")
	}
}

func TestKafkaTLSPlain(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure_%v", fail), func(t *testing.T) {
			auth := &kmsg.SASLAuthenticateResponse{}
			if fail {
				auth.ErrorCode = 58
				auth.ErrorMessage = kmsg.StringPtr("do not echo example-secret")
			}
			replies := []mqReply{
				kafkaVersions(4),
				kafkaReply(&kmsg.SASLHandshakeRequest{Version: 1, Mechanism: "PLAIN"}, &kmsg.SASLHandshakeResponse{SupportedMechanisms: []string{"PLAIN"}}),
				kafkaReply(&kmsg.SASLAuthenticateRequest{Version: 1, SASLAuthBytes: []byte("\x00tester\x00example-secret")}, auth),
			}
			if !fail {
				replies = append(replies, kafkaReply(&kmsg.MetadataRequest{Version: 4, Topics: []kmsg.MetadataRequestTopic{}}, &kmsg.MetadataResponse{}))
			}
			addr, cfg, check := mqPeer(t, true, replies...)
			a, err := newKafka(addr, agentwire.DatabaseEndpoint{User: "tester", Password: "example-secret"}, cfg, check)
			if err != nil {
				t.Fatal(err)
			}
			defer a.close()
			_, err = a.open(t.Context())
			if fail {
				if err == nil || !strings.Contains(err.Error(), "58") || strings.Contains(err.Error(), "secret") {
					t.Fatal("authentication failure not sanitized")
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestKafkaUnsafeMetadataAndBadResponse(t *testing.T) {
	for _, spec := range []struct {
		name, reason string
		reply        mqReply
	}{
		{"old", "API 3", kafkaVersions(3)},
		{"id", "编号", func([]byte) ([]byte, error) { return []byte{0, 0, 0, 9}, nil }},
		{"malformed", "格式", func([]byte) ([]byte, error) { return []byte{0, 0, 0, 1, 0, 0, 0x7f, 0xff, 0xff, 0xff}, nil }},
	} {
		t.Run(spec.name, func(t *testing.T) {
			addr, cfg, check := mqPeer(t, false, spec.reply)
			a, err := newKafka(addr, agentwire.DatabaseEndpoint{}, cfg, check)
			if err != nil {
				t.Fatal(err)
			}
			defer a.close()
			if _, err = a.open(t.Context()); err == nil || !strings.Contains(err.Error(), spec.reason) {
				t.Fatalf("unexpected response %v", err)
			}
		})
	}
}
