package dbnative

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

// Kafka and RocketMQ workers own one socket each. An advertised Broker is
// display data only. Every dial (including recovery after cancellation) is
// checked against the original endpoint and never uses a discovery result.
type mqWire struct {
	address     string
	tlsConfig   *tls.Config
	checkTarget func(string, int) error
	// The pool reserves this worker exclusively during calls. Only close
	// can race a call, including a TLS handshake or a stalled response.
	mu       sync.Mutex
	conn     net.Conn
	closed   bool
	sequence int32
}

func (m *mqWire) dial(ctx context.Context) (net.Conn, error) {
	host, portString, err := net.SplitHostPort(m.address)
	port, parseErr := strconv.Atoi(portString)
	if err != nil || parseErr != nil || host == "" || port < 1 || port > 65535 || m.checkTarget == nil {
		return nil, errors.New("消息服务地址无效或未经授权")
	}
	if err := m.checkTarget(host, port); err != nil {
		return nil, err
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	if m.tlsConfig == nil {
		return d.DialContext(ctx, "tcp", m.address)
	}
	cfg := m.tlsConfig.Clone()
	cfg.ServerName = host
	return (&tls.Dialer{NetDialer: d, Config: cfg}).DialContext(ctx, "tcp", m.address)
}

func (m *mqWire) exchange(parent context.Context, operation func(net.Conn, bool) error) error {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	conn, closed := m.conn, m.closed
	m.mu.Unlock()
	if closed {
		return net.ErrClosed
	}
	fresh := conn == nil
	if fresh {
		var err error
		conn, err = m.dial(ctx)
		if err != nil {
			return err
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			_ = conn.Close()
			return net.ErrClosed
		}
		m.conn = conn
		m.mu.Unlock()
	}
	deadline, _ := ctx.Deadline()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	err := conn.SetDeadline(deadline)
	if err == nil {
		err = operation(conn, fresh)
	}
	stop()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	// Never try to re-align a half-read frame or silently replay a request.
	if err != nil {
		_ = conn.Close()
		m.mu.Lock()
		m.conn = nil
		m.mu.Unlock()
	}
	return err
}

func (m *mqWire) close() {
	m.mu.Lock()
	conn := m.conn
	m.conn, m.closed = nil, true
	m.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (m *mqWire) nextID() int32 {
	m.sequence++
	if m.sequence <= 0 {
		m.sequence = 1
	}
	return m.sequence
}

// Both protocols prefix frames with a network-order length excluding itself.
// Check the length before allocating, independently of the UI's page size.
func mqFrame(conn net.Conn, request []byte, maximum int) ([]byte, error) {
	if len(request) < 4 {
		return nil, errors.New("消息服务请求编码失败")
	}
	if n, err := conn.Write(request); err != nil {
		return nil, err
	} else if n != len(request) {
		return nil, io.ErrShortWrite
	}
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size < 4 || size > uint32(maximum) {
		return nil, fmt.Errorf("消息服务返回无效帧或元数据超过 %d KiB 上限", maximum>>10)
	}
	data := make([]byte, size)
	_, err := io.ReadFull(conn, data)
	return data, err
}

func mqOperation(q p.DBRequest, kafka bool) error {
	if q.Catalog != "" || q.Schema != "" || q.ObjectType != "" || q.OwnerTable != "" || q.SpecificName != "" ||
		q.Cursor != "" || q.ExplainJSON || q.ExpectTransaction || len(q.Batch)+len(q.Edits)+len(q.Params)+len(q.ParamTypes) != 0 ||
		q.Offset < 0 || q.Limit < 0 || len(q.Search) > 512 || !utf8.ValidString(q.Search) {
		return errors.New("消息服务查询参数无效")
	}
	if q.Action == "validate" && q.SQL == "" && q.Table == "" && q.Search == "" && q.Offset == 0 {
		return nil
	}
	if q.Action != "nativeRead" {
		return readOnlyError
	}
	switch q.SQL {
	case "summary", "brokers", "topics":
	case "groups":
		if !kafka {
			return unsupported
		}
	case "topic":
		if kafka && kafkaTopicName.MatchString(q.Table) && q.Table != "." && q.Table != ".." ||
			!kafka && rocketTopicName.MatchString(q.Table) {
			return nil
		}
		return errors.New("请指定有效的主题全名")
	default:
		return unsupported
	}
	if q.Table != "" {
		return errors.New("仅主题详情接受主题参数")
	}
	return nil
}

func mqInfo(product, version string) p.DBResponse {
	return p.DBResponse{ReadOnly: true, Product: product, Version: version, Metadata: &p.DBMetadata{}}
}

// Filter names in the temporary metadata slice before sorting. For example,
// a search for "1" must not also match every single-partition topic.
func mqTopics[T any](ctx context.Context, q p.DBRequest, columns []string, items []T, name func(T) string, render func(T) []any) (p.DBResponse, error) {
	search := strings.ToLower(strings.TrimSpace(q.Search))
	filtered := items[:0]
	for i, item := range items {
		if i%256 == 0 && ctx.Err() != nil {
			return p.DBResponse{}, ctx.Err()
		}
		label := name(item)
		if label == "" {
			return p.DBResponse{}, errors.New("服务端返回了无效主题名称")
		}
		if search == "" || strings.Contains(strings.ToLower(label), search) {
			filtered = append(filtered, item)
		}
	}
	slices.SortFunc(filtered, func(a, b T) int { return cmp.Compare(name(a), name(b)) })
	q.Search = ""
	return mqPage(ctx, q, columns, filtered, render)
}

// The two metadata APIs have no server-side pagination. Sort, filter and
// skip before projecting the page. Do not build an unbounded string matrix.
func mqPage[T any](ctx context.Context, q p.DBRequest, columns []string, items []T, render func(T) []any) (p.DBResponse, error) {
	limit := min(q.Limit, p.DatabasePageLimit)
	if limit <= 0 {
		limit = 100
	}
	search := strings.ToLower(strings.TrimSpace(q.Search))
	rows := make([][]any, 0, min(limit, len(items)))
	more := false
	for i, item := range items {
		if i%256 == 0 && ctx.Err() != nil {
			return p.DBResponse{}, ctx.Err()
		}
		var row []any
		if search != "" {
			row = render(item)
			match := false
			for _, v := range row {
				if s := cell(v); s != nil && strings.Contains(strings.ToLower(*s), search) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		if q.Offset > 0 {
			q.Offset--
			continue
		}
		if len(rows) == limit {
			more = true
			break
		}
		if row == nil {
			row = render(item)
		}
		rows = append(rows, row)
	}
	res := table(columns, rows)
	res.More, res.ReadOnly = more, true
	return res, ctx.Err()
}
