package dbnative

import (
	"crypto/tls"
	"errors"
	"regexp"

	"work-studio/internal/agentwire"
)

var rocketTopicName = regexp.MustCompile("^[%|A-Za-z0-9_-]{1,127}$")

type rocketMQAdapter struct{ mqWire }

func newRocketMQ(addr string, e agentwire.DatabaseEndpoint, cfg *tls.Config, checkTarget func(string, int) error) (adapter, error) {
	if e.User != "" || e.Password != "" {
		return nil, errors.New("RocketMQ NameServer 当前仅支持匿名访问，请勿配置账号或密码")
	}
	return &rocketMQAdapter{mqWire: mqWire{address: addr, tlsConfig: cfg, checkTarget: checkTarget}}, nil
}
