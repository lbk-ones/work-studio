package dbnative

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

type mqReply func(request []byte) (body []byte, err error)

// A loopback peer with an exact, finite sequence of expected requests.
// It has no external service, topic or stateful consumer.
func mqPeer(t *testing.T, secure bool, replies ...mqReply) (string, *tls.Config, func(string, int) error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var cfg *tls.Config
	if secure {
		// Use httptest's built-in loopback certificate on a raw TLS socket.
		tmp := httptest.NewTLSServer(nil)
		roots := x509.NewCertPool()
		roots.AddCert(tmp.Certificate())
		listener = tls.NewListener(listener, &tls.Config{Certificates: tmp.TLS.Certificates, MinVersion: tls.VersionTLS12})
		tmp.Close()
		cfg = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	addr := listener.Addr().String()
	done := make(chan error, 1)
	go func() {
		done <- func() error {
			conn, err := listener.Accept()
			if err != nil {
				return err
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
			for i, reply := range replies {
				var length uint32
				if err = binary.Read(conn, binary.BigEndian, &length); err != nil {
					return fmt.Errorf("request %d: %w", i, err)
				}
				if length > 64<<10 {
					return errors.New("oversized client request")
				}
				msg := make([]byte, length)
				if _, err = io.ReadFull(conn, msg); err != nil {
					return err
				}
				body, err := reply(msg)
				if err != nil {
					return fmt.Errorf("request %d: %w", i, err)
				}
				data := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
				if _, err = conn.Write(append(data, body...)); err != nil {
					return err
				}
			}
			return nil
		}()
	}()
	checks := 0
	t.Cleanup(func() {
		_ = listener.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if checks != 1 {
			t.Errorf("expected one authorized dial, got %d", checks)
		}
	})
	return addr, cfg, func(host string, port int) error {
		checks++
		if actual := net.JoinHostPort(host, strconv.Itoa(port)); actual != addr || checks != 1 {
			return errors.New("unexpected dial")
		}
		return nil
	}
}

func mqCell(r p.DBResponse, i, j int) string {
	if i >= len(r.Rows) || j >= len(r.Rows[i]) || r.Rows[i][j] == nil {
		return ""
	}
	return *r.Rows[i][j]
}

func TestMQRejectBeforeDial(t *testing.T) {
	for _, factory := range []func(string, agentwire.DatabaseEndpoint, *tls.Config, func(string, int) error) (adapter, error){newKafka, newRocketMQ} {
		attempts := 0
		denied := errors.New("not an allowed fixture")
		a, err := factory("127.0.0.1:1", agentwire.DatabaseEndpoint{}, nil, func(host string, port int) error {
			attempts++
			if host != "127.0.0.1" || port != 1 {
				t.Fatal("different endpoint checked")
			}
			return denied
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []p.DBRequest{
			{Action: "query", SQL: "summary"},
			{Action: "pooledRead", SQL: "topics"},
			{Action: "validate", SQL: "topics"},
			{Action: "validate", Search: "topic"},
			{Action: "nativeRead", SQL: "brokers", Schema: "arbitrary"},
			{Action: "nativeRead", SQL: "summary", Catalog: "arbitrary"},
			{Action: "nativeRead", SQL: "topics", ObjectType: "TOPIC"},
			{Action: "nativeRead", SQL: "topic", Table: "example", OwnerTable: "owner"},
			{Action: "nativeRead", SQL: "topics", SpecificName: "item"},
			{Action: "nativeRead", SQL: "topics", Cursor: "previous"},
			{Action: "nativeRead", SQL: "summary", ExplainJSON: true},
			{Action: "nativeRead", SQL: "topics", ExpectTransaction: true},
			{Action: "nativeRead", SQL: "topics", Edits: []p.DBGridEdit{{SQL: "example"}}},
			{Action: "nativeRead", SQL: "topics", Params: []*string{nil}},
			{Action: "nativeRead", SQL: "topics", ParamTypes: []string{"text"}},
			{Action: "nativeRead", SQL: "topics", Limit: -1},
			{Action: "nativeRead", SQL: "topics", Offset: -1},
			{Action: "nativeRead", SQL: "topics; produce"},
			{Action: "nativeRead", SQL: "consume"},
			{Action: "nativeRead", SQL: "createTopic"},
			{Action: "nativeRead", SQL: "topic", Table: "foo\nbar"},
			{Action: "nativeRead", SQL: "topic", Table: strings.Repeat("a", 250)},
			{Action: "nativeRead", SQL: "topic"},
			{Action: "nativeRead", SQL: "summary", Table: "foo"},
			{Action: "nativeRead", SQL: "summary", Batch: [][]*string{{}}},
			{Action: "nativeRead", SQL: "topics", Search: strings.Repeat("s", 513)},
		} {
			if _, err := a.run(t.Context(), q, false); err == nil || attempts != 0 {
				t.Fatalf("unexpected dispatch %q %q", q.Action, q.SQL)
			}
		}
		for i := 1; i <= 2; i++ {
			if _, err := a.open(t.Context()); !errors.Is(err, denied) || attempts != i {
				t.Fatalf("target not checked: %v, %d", err, attempts)
			}
		}
		a.close()
		if _, err := a.open(t.Context()); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("reopened a closed worker: %v", err)
		}
		if _, err := factory("127.0.0.1:1", agentwire.DatabaseEndpoint{User: "u", Password: "p"}, nil, nil); err == nil {
			t.Fatal("accepted credentials over cleartext")
		}
	}
}

func TestMQCancelAndFrameLimits(t *testing.T) {
	for _, mode := range []string{"cancel", "close", "oversized", "empty"} {
		t.Run(mode, func(t *testing.T) {
			client, server := net.Pipe()
			defer server.Close()
			wire := &mqWire{conn: client}
			defer wire.close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				result <- wire.exchange(ctx, func(conn net.Conn, _ bool) error {
					_, err := mqFrame(conn, []byte{0, 0, 0, 0}, 64<<10)
					return err
				})
			}()
			if _, err := io.ReadFull(server, make([]byte, 4)); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "cancel":
				cancel()
			case "close":
				wire.close()
			case "oversized", "empty":
				var size uint32
				if mode == "oversized" {
					size = 0xffffffff
				}
				if err := binary.Write(server, binary.BigEndian, size); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-result:
				if err == nil || mode == "cancel" && !errors.Is(err, context.Canceled) || wire.conn != nil {
					t.Fatalf("stale connection or wrong error: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("read was not interrupted")
			}
		})
	}
}
