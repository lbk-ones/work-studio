package dbnative

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func rocketReply(code int, topic, body string) mqReply {
	return func(request []byte) ([]byte, error) {
		if len(request) < 4 || int(binary.BigEndian.Uint32(request)) != len(request)-4 {
			return nil, errors.New("invalid request header length")
		}
		var h struct {
			Code, Opaque, Flag int
			Language           string
			ExtFields          map[string]string
		}
		if err := json.Unmarshal(request[4:], &h); err != nil || h.Code != code || h.Opaque < 1 || h.Flag != 0 || h.Language != "GO" {
			return nil, errors.New("unexpected NameServer command")
		}
		if topic == "" && len(h.ExtFields) != 0 || topic != "" && (h.ExtFields["topic"] != topic || h.ExtFields["acceptStandardJsonOnly"] != "true" || len(h.ExtFields) != 2) {
			return nil, errors.New("unexpected NameServer arguments")
		}
		head := fmt.Sprintf(`{"code":0,"opaque":%d,"flag":1}`, h.Opaque)
		frame := binary.BigEndian.AppendUint32(nil, uint32(len(head)))
		return append(append(frame, head...), body...), nil
	}
}

func TestRocketMQReadOnlyNameServer(t *testing.T) {
	const cluster = `{"brokerAddrTable":{"node":{"cluster":"prod","brokerName":"node","brokerAddrs":{1:"replica.invalid:10911",0:"master.invalid:10911"},"zoneName":"az-1"}},"clusterAddrTable":{"prod":["node"]}}`
	const topics = `{"topicList":["stock","orders-2","orders"]}`
	const route = `{"queueDatas":[{"brokerName":"node","readQueueNums":3,"writeQueueNums":2,"perm":4,"topicSysFlag":1}],"brokerDatas":[{"brokerName":"node","cluster":"prod","brokerAddrs":{"0":"master.invalid:10911"}}]}`
	addr, cfg, check := mqPeer(t, true, rocketReply(106, "", cluster), rocketReply(106, "", cluster), rocketReply(106, "", cluster),
		rocketReply(206, "", topics), rocketReply(206, "", topics), rocketReply(105, "orders", route))
	a, err := newRocketMQ(addr, agentwire.DatabaseEndpoint{}, cfg, check)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if r, err := a.open(t.Context()); err != nil || !r.ReadOnly || r.Product != "Apache RocketMQ" {
		t.Fatalf("open %v, %v", r, err)
	}
	if _, err = a.run(t.Context(), p.DBRequest{Action: "nativeRead", SQL: "groups"}, false); err == nil {
		t.Fatal("unsupported group access")
	}
	read := func(sql, name, search string, offset int) p.DBResponse {
		t.Helper()
		r, err := a.run(t.Context(), p.DBRequest{Action: "nativeRead", SQL: sql, Table: name, Search: search, Offset: offset, Limit: 1}, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Rows) != 1 || r.Truncated || !r.ReadOnly {
			t.Fatal("unexpected page")
		}
		return r
	}
	if r := read("summary", "", "", 0); mqCell(r, 0, 0) != addr || mqCell(r, 0, 1) != "1" || mqCell(r, 0, 3) != "2" || mqCell(r, 0, 4) != "true" {
		t.Fatal("missing cluster information")
	}
	if r := read("brokers", "", "", 0); mqCell(r, 0, 3) != "master.invalid:10911" || !r.More {
		t.Fatal("missing sorted master")
	}
	if r := read("topics", "", "ORDER", 0); mqCell(r, 0, 0) != "orders" || !r.More {
		t.Fatal("topic filter ignored")
	}
	if r := read("topics", "", "ORDER", 1); mqCell(r, 0, 0) != "orders-2" || r.More {
		t.Fatal("topic pagination failed")
	}
	if r := read("topic", "orders", "", 0); mqCell(r, 0, 1) != "prod" || mqCell(r, 0, 2) != "3" || mqCell(r, 0, 3) != "2" || mqCell(r, 0, 4) != "true" || mqCell(r, 0, 5) != "false" || mqCell(r, 0, 8) != "master.invalid:10911" {
		t.Fatal("incorrect queue route")
	}
}

func TestRocketMQInvalidFrames(t *testing.T) {
	for _, header := range []string{
		`{"code":0,"opaque":9,"flag":1}`,
		`{"code":0,"opaque":1,"flag":0}`,
		`{"opaque":1,"flag":1}`,
		`{"code":17,"opaque":1,"flag":1,"remark":"private"}`,
		`{"code":0,"opaque":1,"flag":1}`,
		"",
	} {
		t.Run("reject", func(t *testing.T) {
			addr, cfg, check := mqPeer(t, false, func(_ []byte) ([]byte, error) {
				frame := binary.BigEndian.AppendUint32(nil, uint32(len(header)))
				if header == "" {
					frame[0] = 1
				}
				return append(append(frame, header...), `{}`...), nil
			})
			a, err := newRocketMQ(addr, agentwire.DatabaseEndpoint{}, cfg, check)
			if err != nil {
				t.Fatal(err)
			}
			defer a.close()
			if _, err = a.open(t.Context()); err == nil || strings.Contains(err.Error(), "private") {
				t.Fatal("bad or unfiltered NameServer response accepted")
			}
		})
	}
}

func TestRocketMQFastJSONBoundaries(t *testing.T) {
	in := []byte(`{"note":"abc\"{2: ,3: \\ end","brokerAddrs":{0:"a", 12:"b"},"ids":[1,2,3]}`)
	want := []byte(`{"note":"abc\"{2: ,3: \\ end","brokerAddrs":{"0":"a", "12":"b"},"ids":[1,2,3]}`)
	if out, err := rocketJSON(in); err != nil || !bytes.Equal(out, want) || !json.Valid(out) {
		t.Fatalf("numeric key repair: %s %v", out, err)
	}
	for _, input := range [][]byte{bytes.Repeat([]byte("["), 33), bytes.Repeat([]byte("0,"), 150001), {0xff}} {
		if _, err := rocketJSON(input); err == nil {
			t.Fatal("no metadata bound")
		}
	}
}
