package dbnative

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"

	"github.com/redis/go-redis/v9"
)

// Leave room for JSON escaping, column metadata and the Agent envelope.
const redisKeyPageBytes = 384 << 10

//go:embed redis_key_read.lua
var redisKeyRead string

//go:embed redis_key_write.lua
var redisKeyWrite string

var (
	redisStreamID   = regexp.MustCompile(`^[0-9]{1,20}-[0-9]{1,20}$`)
	redisScanCursor = regexp.MustCompile(`^[0-9]{1,20}(:[0-9]{1,10})?$`)
	errRedisBinary  = errors.New("Redis 数据包含非 UTF-8 字节，无法用文本编辑器安全展示或修改")
	errRedisLarge   = errors.New("Redis 单条数据过大，无法安全编辑")
	errRedisCursor  = errors.New("Redis 分页位置无效，请刷新")
)

// Pointers distinguish an absent field from an empty Redis string.
type redisKeyRequest struct {
	Op, Type, Cursor                                          string
	Key, NewKey, Field, Value, Score, Previous, PreviousScore *string
	TTL                                                       int64
}

func redisKey(ctx context.Context, c redis.UniversalClient, q p.DBRequest, ro bool) (p.DBResponse, error) {
	var res p.DBResponse
	var req redisKeyRequest
	d := json.NewDecoder(strings.NewReader(q.SQL))
	d.DisallowUnknownFields()
	if !utf8.ValidString(q.SQL) || !json.Valid([]byte(q.SQL)) || d.Decode(&req) != nil || req.Key == nil {
		return res, errors.New("Redis 键请求无效")
	}
	if req.Op == "read" {
		if q.Action != "nativeRead" {
			return res, unsupported
		}
		return req.read(ctx, c, q.Limit)
	}
	if ro || q.Action != "query" {
		return res, readOnlyError
	}
	keys, args, err := req.writeArgs()
	if err != nil {
		return res, err
	}
	exists, err := c.Eval(ctx, redisKeyWrite, keys, args...).Int64()
	if err != nil {
		return res, redisKeyError(err, "EVAL")
	}
	res.Affected = 1
	if exists == 0 {
		res.Message = "键已删除"
	}
	return res, nil
}

func redisKeyError(err error, command string) error {
	switch {
	case redis.HasErrorPrefix(err, "CROSSSLOT"):
		return errors.New("Redis Cluster 重命名要求新旧键位于同一哈希槽")
	case redis.HasErrorPrefix(err, "NOPERM"), strings.Contains(err.Error(), "ACL failure"):
		return fmt.Errorf("Redis ACL 权限不足，请核对 %s 及对应数据命令的权限", command)
	case strings.HasPrefix(err.Error(), "WS "):
		return errors.New(strings.TrimPrefix(err.Error(), "WS "))
	}
	return err
}

func (req redisKeyRequest) writeArgs() ([]string, []any, error) {
	bad := errors.New("Redis 键类型、操作或参数无效")
	switch req.Type {
	case "hash", "list", "set", "zset", "string", "stream":
	default:
		return nil, nil, bad
	}
	keys := []string{*req.Key}
	if req.Op == "create" || req.Op == "expire" {
		if req.TTL != -1 && (req.TTL <= 0 || req.TTL > math.MaxInt32) {
			return nil, nil, errors.New("Redis 有效期必须为 -1（永久）或 1 到 2147483647 秒")
		}
	}
	switch req.Op {
	case "rename":
		if req.NewKey == nil || *req.NewKey == "" || *req.Key == *req.NewKey {
			return nil, nil, errors.New("请指定不同的新键名")
		}
		keys = append(keys, *req.NewKey)
	case "expire":
	case "create":
		if *req.Key == "" {
			return nil, nil, errors.New("请输入 Redis 键名")
		}
	case "add":
		if req.Type == "string" {
			return nil, nil, bad
		}
	case "update", "remove":
		if req.Previous == nil || req.Type == "stream" && req.Op == "update" || req.Type == "string" && req.Op == "remove" {
			return nil, nil, bad
		}
		switch req.Type {
		case "list":
			if _, err := strconv.ParseUint(textArg(req.Field), 10, 32); err != nil {
				return nil, nil, errors.New("Redis 列表下标无效")
			}
		case "zset":
			if req.PreviousScore == nil {
				return nil, nil, bad
			}
		case "stream":
			if !redisStreamID.MatchString(textArg(req.Field)) {
				return nil, nil, errors.New("Redis Stream 消息 ID 无效")
			}
		}
	default:
		return nil, nil, bad
	}
	if req.Op != "rename" && req.Op != "expire" {
		if req.Type == "hash" && req.Field == nil || req.Op != "remove" && req.Value == nil {
			return nil, nil, bad
		}
		if req.Type == "zset" && req.Op != "remove" {
			if score, err := strconv.ParseFloat(textArg(req.Score), 64); err != nil || math.IsNaN(score) || math.IsInf(score, 0) {
				return nil, nil, errors.New("Redis 有序集合分数无效")
			}
		}
		if len(textArg(req.Value))+len(textArg(req.Field))+len(textArg(req.Score)) > redisKeyPageBytes {
			return nil, nil, errRedisLarge
		}
	}
	var marker string
	if req.Op == "remove" && req.Type == "list" {
		marker = "\x00workstudio:" + p.ID()
	}
	args := []any{req.Op, req.Type, req.TTL, textArg(req.Field), textArg(req.Value), textArg(req.Score),
		textArg(req.Previous), textArg(req.PreviousScore), marker}
	if req.Type == "stream" && req.Op != "rename" && req.Op != "expire" {
		raw := req.Value
		if req.Op == "remove" {
			raw = req.Previous
		}
		fields, err := redisStreamFields(*raw)
		if err != nil {
			return nil, nil, err
		}
		args = append(args, fields...)
	}
	return keys, args, nil
}

func textArg(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Stream fields are ordered and can repeat. Keep their sequence across
// display and optimistic deletion, including numbers larger than 2^53.
func redisStreamFields(raw string) ([]any, error) {
	bad := errors.New("Redis Stream 消息需为非空 JSON 对象，最多 256 个字段，值为字符串、数字或布尔值")
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	if token, err := d.Token(); err != nil || token != json.Delim('{') || !json.Valid([]byte(raw)) {
		return nil, bad
	}
	var args []any
	for d.More() {
		k, err := d.Token()
		if err != nil || len(args) >= 512 {
			return nil, bad
		}
		v, err := d.Token()
		if err != nil {
			return nil, bad
		}
		switch v.(type) {
		case string, json.Number, bool:
			args = append(args, k, fmt.Sprint(v))
		default:
			return nil, bad
		}
	}
	if len(args) == 0 {
		return nil, bad
	}
	return args, nil
}

func (req redisKeyRequest) read(ctx context.Context, c redis.UniversalClient, limit int) (p.DBResponse, error) {
	var res p.DBResponse
	key := *req.Key
	kind, err := c.Type(ctx, key).Result()
	if err != nil {
		return res, redisKeyError(err, "TYPE")
	}
	cursor := req.Cursor
	if cursor == "" {
		cursor = "0"
	}
	switch kind {
	case "none":
		return res, errors.New("Redis 键不存在或已过期")
	case "string":
		if cursor != "0" {
			return res, errRedisCursor
		}
		// GETRANGE bounds the reply even if a concurrent SET grows the key.
		value, err := c.GetRange(ctx, key, 0, redisKeyPageBytes).Result()
		if err != nil {
			return res, redisKeyError(err, "GETRANGE")
		}
		if len(value) > redisKeyPageBytes {
			return res, errRedisLarge
		}
		ttl, err := c.TTL(ctx, key).Result()
		if err != nil {
			return res, redisKeyError(err, "TTL")
		}
		if ttl == -2 {
			return res, errors.New("Redis 键不存在或已过期")
		}
		seconds := int64(-1)
		if ttl >= 0 {
			seconds = int64(ttl / time.Second)
		}
		return redisKeyPage([]any{kind, seconds, int64(len(value)), "", []any{"", value, ""}})
	case "hash", "set":
		if !redisScanCursor.MatchString(cursor) {
			return res, errRedisCursor
		}
	case "list", "zset":
		if _, err := strconv.ParseUint(cursor, 10, 32); err != nil {
			return res, errRedisCursor
		}
	case "stream":
		if cursor != "0" && !redisStreamID.MatchString(cursor) {
			return res, errRedisCursor
		}
	default:
		return res, fmt.Errorf("暂不支持编辑该 Redis 键类型 %s", kind)
	}

	args := []any{kind, cursor, min(max(limit, 1), 100), redisKeyPageBytes}
	page, err := c.EvalRO(ctx, redisKeyRead, []string{key}, args...).Slice()
	command := "EVAL_RO"
	if err != nil && redis.HasErrorPrefix(err, "unknown command") {
		// Redis <7 lacks EVAL_RO. Only the fixed read script is permitted.
		command = "EVAL"
		page, err = c.Eval(ctx, redisKeyRead, []string{key}, args...).Slice()
	}
	if err != nil {
		return res, redisKeyError(err, command)
	}
	return redisKeyPage(page)
}

func redisKeyPage(page []any) (p.DBResponse, error) {
	var res p.DBResponse
	bad := errors.New("Redis 键详情响应格式无效")
	if len(page) < 4 {
		return res, bad
	}
	var rows [][]any
	for _, item := range page[4:] {
		row, ok := item.([]any)
		if !ok || len(row) != 3 {
			return res, bad
		}
		if page[0] == "stream" {
			fields, ok := row[1].([]any)
			if !ok || len(fields)%2 != 0 {
				return res, bad
			}
			var jsonValue strings.Builder
			jsonValue.WriteByte('{')
			for i, part := range fields {
				s, ok := part.(string)
				if !ok || !utf8.ValidString(s) {
					return res, errRedisBinary
				}
				if i%2 == 1 {
					jsonValue.WriteByte(':')
				} else if i > 0 {
					jsonValue.WriteByte(',')
				}
				data, _ := json.Marshal(s)
				jsonValue.Write(data)
			}
			jsonValue.WriteByte('}')
			row[1] = jsonValue.String()
		}
		for _, v := range row {
			if text, ok := v.(string); !ok || !utf8.ValidString(text) {
				return res, errRedisBinary
			}
		}
		rows = append(rows, append(page[:4:4], row...))
	}
	if len(rows) == 0 {
		rows = append(rows, page[:4])
	}
	return table([]string{"type", "ttl", "total", "next", "field", "value", "score"}, rows), nil
}
