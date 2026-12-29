package dbnative

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func TestRedisKeyGuards(t *testing.T) {
	ctx := t.Context()
	q := p.DBRequest{Action: "query", ObjectType: "REDIS KEY", SQL: `{"op":"expire","key":"a","type":"string","ttl":12}`}
	if _, err := redisKey(ctx, nil, q, true); !errors.Is(err, readOnlyError) {
		t.Fatalf("read-only query: %v", err)
	}
	for _, action := range []string{"nativeRead", "pooledRead"} {
		q.Action = action
		if _, err := redisKey(ctx, nil, q, false); !errors.Is(err, readOnlyError) {
			t.Fatalf("%s write: %v", action, err)
		}
	}
	q.Action = "query"
	for _, sql := range []string{
		`@1 SET x y`, `{"op":"read","key":"a"}`, `{"op":"create","type":"list","key":"a","value":"x"}`,
		`{"op":"expire","type":"hash","key":"a","ttl":0}`, `{"op":"rename","type":"string","key":"a","newKey":"a"}`,
		`{"op":"add","type":"hash","key":"a","value":"x"}`, `{"op":"add","type":"zset","key":"a","value":"x","score":"NaN"}`,
		`{"op":"add","type":"stream","key":"a","value":"{}"}`, `{"op":"update","type":"string","key":"a","value":"x"}`,
		`{"op":"remove","type":"list","key":"a","field":"-1","previous":"x"}`,
		`{"op":"update","type":"stream","key":"a","field":"1-0","value":"x","previous":"x"}`,
		`{"op":"remove","type":"zset","key":"a","previous":"x"}`,
	} {
		q.SQL = sql
		if _, err := redisKey(ctx, nil, q, false); err == nil {
			t.Fatalf("accepted %s", sql)
		}
	}
}

func TestRedisKeyResponse(t *testing.T) {
	page, err := redisKeyPage([]any{"stream", int64(-1), int64(1), "", []any{"42-1", []any{"x", "one", "x", "two"}, ""}})
	if err != nil || *page.Rows[0][5] != `{"x":"one","x":"two"}` {
		t.Fatal("lost repeated stream field", err)
	}
	args, err := redisStreamFields(`{"x":9007199254740993,"y":false,"x":"two"}`)
	if err != nil || !slices.Equal(args, []any{"x", "9007199254740993", "y", "false", "x", "two"}) {
		t.Fatalf("stream values changed: %v, %v", args, err)
	}
	for _, value := range []any{"\xff", []any{"field", "\xff"}} {
		kind := "string"
		if _, ok := value.([]any); ok {
			kind = "stream"
		}
		if _, err := redisKeyPage([]any{kind, int64(-1), int64(1), "", []any{"", value, ""}}); !errors.Is(err, errRedisBinary) {
			t.Fatal("invalid UTF-8 accepted", err)
		}
	}
}

// Set WORK_STUDIO_TEST_REDIS_PORT to the loopback port of a disposable
// standalone Redis. Only random test keys in DB 0 and 1 are used.
func TestRedisKeyEditing(t *testing.T) {
	testRedisKeyEditing(t, os.Getenv("WORK_STUDIO_TEST_REDIS_PORT"), false)
}

func TestRedisKeyCluster(t *testing.T) {
	testRedisKeyEditing(t, os.Getenv("WORK_STUDIO_TEST_REDIS_CLUSTER_PORT"), true)
}

func testRedisKeyEditing(t *testing.T, port string, cluster bool) {
	t.Helper()
	if port == "" {
		t.Skip("requires disposable Redis")
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	endpoint := agentwire.DatabaseEndpoint{Engine: "redis", Host: "127.0.0.1", Port: n}
	if cluster {
		endpoint.Options = map[string]string{"redisMode": "cluster"}
	}
	session, _, err := Open(ctx, endpoint,
		func(host string, port int) error {
			if host != "127.0.0.1" || port != n {
				return errors.New("unexpected Redis target")
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	c := session.backend.(*redisAdapter).client
	prefix := "dbnative:键 with spaces:{" + p.ID() + "}"
	var keys []string
	defer func() { _ = c.Del(ctx, keys...).Err() }()
	type params = map[string]any
	var key, kind string
	db := "0"
	limit := 1
	run := func(op string, args params, wantError string) p.DBResponse {
		t.Helper()
		q := p.DBRequest{Catalog: db, Action: "query", ObjectType: "REDIS KEY", Limit: limit}
		if args == nil {
			args = params{}
		}
		args["op"], args["key"] = op, key
		if op == "read" {
			q.Action = "nativeRead"
		} else {
			args["type"] = kind
		}
		sql, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		q.SQL = string(sql)
		res, err := session.Call(ctx, q)
		if wantError != "" {
			if err == nil || !strings.Contains(err.Error(), wantError) {
				t.Fatalf("%s %s: got %v, wanted %q", kind, op, err, wantError)
			}
		} else if err != nil || op != "read" && res.Affected != 1 || op == "read" && (len(res.Rows) != 1 || res.More || res.Cursor != "" || *res.Rows[0][0] != kind) {
			t.Fatalf("%s %s: %+v %v", kind, op, res, err)
		}
		return res
	}
	read := func(cursor string) []*string {
		t.Helper()
		return run("read", params{"cursor": cursor}, "").Rows[0]
	}
	for _, typ := range []string{"string", "hash", "set", "zset", "list", "stream"} {
		kind, key = typ, prefix+typ
		keys = append(keys, key)
		value := "first"
		if kind == "stream" {
			value = `{"message":"first"}`
		}
		create := params{"ttl": 100, "field": "a", "value": value, "score": "0.25"}
		run("create", create, "")
		run("create", create, "已存在")
		row := read("")
		if *row[5] != value || *row[1] == "-1" {
			t.Fatalf("%s wrong initial row", kind)
		}
		expiry := c.PExpireTime(ctx, key).Val()
		if kind != "stream" {
			update := params{"field": *row[4], "previous": value, "previousScore": *row[6], "value": "new", "score": "2"}
			run("update", update, "")
			run("update", update, "变化")
			if *read("")[5] != "new" || c.PExpireTime(ctx, key).Val() != expiry {
				t.Fatalf("%s update lost data or TTL", kind)
			}
		}
		if kind == "string" {
			continue
		}
		second := "second"
		if kind == "stream" {
			second = `{"message":"second"}`
		}
		add := params{"value": second, "field": "b", "score": "3"}
		run("add", add, "")
		if kind == "hash" || kind == "zset" || kind == "set" {
			run("add", add, "已存在")
		}
		if kind == "set" || kind == "zset" {
			run("update", params{"previous": "new", "previousScore": "2", "value": "second", "score": "8"}, "已存在")
		}
		if kind == "zset" {
			run("update", params{"previous": "new", "previousScore": "1", "value": "new", "score": "7"}, "变化")
			if c.ZScore(ctx, key, "new").Val() != 2 || c.ZScore(ctx, key, "second").Val() != 3 {
				t.Fatal("score changed after rejected update")
			}
		}
		first := read("")
		if *first[3] == "" || *first[2] != "2" {
			t.Fatalf("%s missing page", kind)
		}
		last := read(*first[3])
		if *last[3] != "" || *first[5] == *last[5] {
			t.Fatalf("%s repeated page", kind)
		}
		if kind == "list" {
			run("add", params{"value": "new"}, "")
			run("remove", params{"field": "2", "previous": "new"}, "")
			if !slices.Equal(c.LRange(ctx, key, 0, 1).Val(), []string{"new", "second"}) {
				t.Fatal("removed wrong duplicate")
			}
		}
		run("remove", params{"field": *last[4], "previous": *last[5], "previousScore": *last[6]}, "")
		if *read("")[2] != "1" || c.PExpireTime(ctx, key).Val() != expiry {
			t.Fatalf("%s remove lost data or TTL", kind)
		}
		removed := run("remove", params{"field": *first[4], "previous": *first[5], "previousScore": *first[6]}, "")
		if kind == "stream" {
			if empty := read(""); empty[5] != nil || *empty[2] != "0" {
				t.Fatal("empty stream has no metadata")
			}
			if removed.Message != "" {
				t.Fatal("empty stream reported deleted")
			}
		} else if removed.Message != "键已删除" {
			t.Fatal("last member did not delete key")
		}
	}
	key, kind = prefix+"string", "string"
	run("rename", params{"newKey": prefix + "stream"}, "已存在")
	if cluster {
		slot, err := c.ClusterKeySlot(ctx, key).Result()
		if err != nil {
			t.Fatal(err)
		}
		other := "{other}" + prefix
		if c.ClusterKeySlot(ctx, other).Val() == slot {
			other = "{another}" + prefix
		}
		run("rename", params{"newKey": other}, "同一哈希槽")
	}
	run("rename", params{"newKey": prefix + "renamed"}, "")
	run("read", nil, "不存在")
	key = prefix + "renamed"
	keys = append(keys, key)
	run("expire", params{"ttl": -1}, "")
	if *read("")[1] != "-1" {
		t.Fatal("PERSIST did not clear TTL")
	}
	db = "1"
	if cluster {
		run("read", nil, "仅支持数据库 0")
	} else {
		run("read", nil, "不存在")
		run("create", params{"value": "db1", "ttl": 30}, "")
		if *read("")[5] != "db1" {
			t.Fatal("wrong DB")
		}
	}
	db = "0"
	if *read("")[5] != "new" {
		t.Fatal("DB selection leaked")
	}
	for _, v := range []string{"\xff", strings.Repeat("x", redisKeyPageBytes+1)} {
		if err := c.Set(ctx, key, v, time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
		want := "UTF-8"
		if len(v) > 1 {
			want = "过大"
		}
		run("read", nil, want)
	}
	if err := c.PExpireAt(ctx, key, time.Unix(1, 0)).Err(); err != nil {
		t.Fatal(err)
	}
	run("update", params{"previous": "", "value": "recreated"}, "不存在")
	if c.Exists(ctx, key).Val() != 0 {
		t.Fatalf("%s was recreated", key)
	}

	// A single HSCAN can exceed a page even with a small element count.
	kind, limit = "hash", 100
	large := strings.Repeat("v", redisKeyPageBytes/2)
	if err := c.HSet(ctx, key, "a", large, "b", large).Err(); err != nil {
		t.Fatal(err)
	}
	one := read("")
	if *one[3] == "" {
		t.Fatal("lost continuation inside HSCAN")
	}
	two := read(*one[3])
	if *two[3] != "" || *one[4] == *two[4] || *two[5] != large {
		t.Fatal("incorrect HSCAN continuation")
	}
	if err := c.HSet(ctx, key, "a", "\xff", "b", "ok").Err(); err != nil {
		t.Fatal(err)
	}
	run("read", nil, "UTF-8")
	kind = "list"
	run("add", params{"value": "bad type"}, "变化")
}
