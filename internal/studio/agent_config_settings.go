package studio

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"reflect"
	"strings"
	"unicode/utf8"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

type configFields map[string]any

// 重新编码会改变键的顺序。禁止同一设置同时使用多个大小写拼法，避免重排时改变身份或权限。
func (fields configFields) checkNames(schema any) error {
	t := reflect.TypeOf(schema)
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		for actual := range fields {
			if actual != name && strings.EqualFold(actual, name) {
				return fmt.Errorf("agent.json 中 %s 字段的大小写不规范", name)
			}
		}
	}
	return nil
}

// 读写共用同一个明确的字段集合。白名单命令参数可能含密钥，JDK 可执行路径由服务器管理。
func editableAgentSettings(cfg agentruntime.Config) configFields {
	if cfg.MaxConcurrency == 0 {
		cfg.MaxConcurrency = 1
	}
	if cfg.Directories == nil {
		cfg.Directories = map[string]string{}
	}
	db := cfg.Database
	if db.MaxSessions == 0 {
		db.MaxSessions = agentruntime.DefaultDatabaseConnections
	}
	if db.IdleMinutes == 0 {
		db.IdleMinutes = 30
	}
	return configFields{
		"workDir":               cfg.WorkDir,
		"maxConcurrency":        cfg.MaxConcurrency,
		"authorizedDirectories": cfg.Directories,
		"redactEnv":             append([]string{}, cfg.RedactEnv...),
		"systemTools":           append([]string{}, cfg.SystemTools...),
		"database": configFields{
			"enabled": db.Enabled, "readOnly": db.ReadOnly, "fileAccess": db.FileAccess,
			"allowedHosts": append([]string{}, db.AllowedHosts...),
			"maxSessions":  db.MaxSessions, "idleMinutes": db.IdleMinutes,
		},
		"shell": configFields{
			"enabled": cfg.Shell.Enabled, "allowlistEnabled": cfg.Shell.AllowlistEnabled, "directory": cfg.Shell.Directory,
		},
	}
}

// encoding/json 默认接受重复键和大小写别名。编辑前拒绝歧义，保留未知字段的数字精度。
// 原文件可以用 null 表示空列表，但表单必须提交准确的类型。
func parseAgentConfig(data []byte, form bool) (configFields, error) {
	invalid := errors.New("agent.json 应为有效的 JSON 对象")
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, invalid
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		token, err := dec.Token()
		if err != nil || depth > 100 {
			return nil, invalid
		}
		switch token {
		case json.Delim('{'):
			obj := configFields{}
			for dec.More() {
				key, err := dec.Token()
				name, ok := key.(string)
				if err != nil || !ok {
					return nil, invalid
				}
				if _, exists := obj[name]; exists {
					return nil, errors.New("agent.json 存在重复字段，请检查配置")
				}
				obj[name], err = read(depth + 1)
				if err != nil {
					return nil, err
				}
			}
			_, err = dec.Token()
			return obj, err
		case json.Delim('['):
			list := []any{}
			for dec.More() {
				item, err := read(depth + 1)
				if err != nil {
					return nil, err
				}
				list = append(list, item)
			}
			_, err = dec.Token()
			return list, err
		case nil:
			if form {
				return nil, errors.New("可编辑配置不接受 null，请填写相应的空字符串、列表或对象")
			}
		}
		return token, nil
	}
	value, err := read(0)
	if err != nil {
		return nil, err
	}
	fields, ok := value.(configFields)
	if !ok {
		return nil, invalid
	}
	if err := fields.checkNames(agentruntime.Config{}); err != nil {
		return nil, err
	}
	if db, ok := fields["database"].(configFields); ok {
		if err := db.checkNames(agentruntime.DatabaseConfig{}); err != nil {
			return nil, err
		}
	}
	if shell, ok := fields["shell"].(configFields); ok {
		if err := shell.checkNames(agentruntime.ShellConfig{}); err != nil {
			return nil, err
		}
	}
	return fields, nil
}

// 表单必须完整提交可编辑部分，不能用遗漏字段的方式意外关闭限制。
func mergeAgentSettings(original, editable configFields, content []byte, root string) ([]byte, error) {
	form, err := parseAgentConfig(content, true)
	if err != nil {
		return nil, err
	}
	if err := original.applySettings(editable, form); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(original, "", "  ")
	if err != nil || len(data) > agentConfigLimit {
		clear(data)
		return nil, errors.New("合并后的 agent.json 无效或超过 1 MiB")
	}
	var cfg agentruntime.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		clear(data)
		return nil, errors.New("agent.json 配置类型不正确，请核对数字、开关、字符串和列表")
	}
	if err := validateAgentSettings(cfg, root); err != nil {
		clear(data)
		return nil, err
	}
	return data, nil
}

func (dst configFields) applySettings(editable, form configFields) error {
	if len(form) != len(editable) {
		return errors.New("配置中存在不可编辑或缺失的字段，请重新读取后修改")
	}
	for key, template := range editable {
		value, ok := form[key]
		if !ok {
			return fmt.Errorf("缺少可编辑字段 %s，请重新读取后修改", key)
		}
		if group, ok := template.(configFields); ok {
			nested, _ := dst[key].(configFields)
			if nested == nil {
				nested = configFields{}
			}
			submitted, _ := value.(configFields)
			if err := nested.applySettings(group, submitted); err != nil {
				return err
			}
			value = nested
		}
		dst[key] = value
	}
	return nil
}

func validateAgentSettings(cfg agentruntime.Config, root string) error {
	if cfg.MaxConcurrency < 1 || cfg.MaxConcurrency > 64 {
		return errors.New("maxConcurrency 必须在 1 至 64 之间")
	}
	// 桌面端可能为 Windows，远端一键安装始终使用 Linux 路径。
	absolute := func(dir string) bool { return path.IsAbs(dir) && !strings.ContainsAny(dir, "\x00\r\n") }
	work := cfg.WorkDir
	if work == "" {
		work = path.Join(root, "workspaces")
	}
	if !absolute(work) || cfg.Shell.Directory != "" && !absolute(cfg.Shell.Directory) {
		return errors.New("workDir 和 shell.directory 请填写 Linux 绝对路径或留空")
	}
	for alias, dir := range cfg.Directories {
		if !p.ValidLabel(alias) || !absolute(dir) {
			return errors.New("authorizedDirectories 需要有效的目录别名和 Linux 绝对路径")
		}
		for _, private := range []string{root, work} {
			a, b := strings.TrimSuffix(path.Clean(dir), "/")+"/", strings.TrimSuffix(path.Clean(private), "/")+"/"
			if strings.HasPrefix(a, b) || strings.HasPrefix(b, a) {
				return errors.New("授权目录不能与 Agent 安装目录或工作目录重叠")
			}
		}
	}
	for _, name := range cfg.SystemTools {
		if !p.ValidLabel(name) {
			return errors.New("systemTools 请填写有效的工具名称")
		}
	}
	for _, key := range cfg.RedactEnv {
		if strings.TrimSpace(key) == "" || strings.ContainsAny(key, "=\x00\r\n") {
			return errors.New("redactEnv 请填写有效的环境变量名")
		}
	}
	if cfg.Database.MaxSessions < 1 || cfg.Database.IdleMinutes < 1 {
		return errors.New("数据库连接上限和空闲分钟数必须大于 0")
	}
	// 仅在副本上检查目标列表和范围，不把服务器的 Java 路径交给本机 filepath 解释。
	if cfg.Database.Enabled && cfg.Database.Java != "" && !absolute(cfg.Database.Java) {
		return errors.New("请先在服务器上为 database.java 配置 Linux 绝对路径")
	}
	cfg.Database.Enabled = true
	cfg.Database.Java = ""
	if err := cfg.ValidateDatabase(); err != nil {
		return errors.New("数据库连接上限应为 1 至 32，空闲分钟数为 1 至 1440，允许目标请逐一填写主机和端口")
	}
	if cfg.Shell.Enabled && cfg.Shell.AllowlistEnabled {
		if len(cfg.Shell.Allowlist) > 256 {
			return errors.New("远端 Shell 白名单最多支持 256 个命令")
		}
		for key, args := range cfg.Shell.Allowlist {
			if !p.ValidLabel(key) || len(args) == 0 || !absolute(args[0]) {
				return errors.New("请先在服务器上核对 Shell 白名单中的别名和可执行文件绝对路径")
			}
			for _, arg := range args {
				if strings.ContainsRune(arg, 0) {
					return errors.New("请先在服务器上核对 Shell 白名单中的命令参数")
				}
			}
		}
	}
	return nil
}
