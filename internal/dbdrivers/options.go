package dbdrivers

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var (
	optionName        = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,127}$`)
	optionPunctuation = strings.NewReplacer(".", "", "_", "", "-", "")
	appLabel          = regexp.MustCompile(`^[\p{L}\p{N} _.()\-+]{1,128}$`)
	zoneName          = regexp.MustCompile(`^[A-Za-z0-9_:+\-]+(/[A-Za-z0-9_+\-]+)*$`)
	charsetName       = regexp.MustCompile(`^[A-Za-z0-9_.\-]+$`)
	schemaNames       = regexp.MustCompile(`^[\p{L}\p{N}_$]+(,[\p{L}\p{N}_$]+)*$`)
)

func validOption(name, value string) bool {
	switch name {
	case "applicationName", "ApplicationName", "clientProgramName", "appName":
		return appLabel.MatchString(value)
	case "currentSchema":
		return schemaNames.MatchString(value)
	case "serverTimezone", "connectionTimeZone":
		return zoneName.MatchString(value)
	case "characterEncoding", "CLIENT_LOCALE", "DB_LOCALE":
		return charsetName.MatchString(value)
	case "selectMethod":
		return value == "direct" || value == "cursor"
	case "datetimeParameterType":
		return value == "datetime" || value == "datetime2" || value == "datetimeoffset"
	case "stringtype":
		return value == "unspecified" || value == "varchar"
	case "MODE":
		return slices.Contains([]string{"REGULAR", "STRICT", "LEGACY", "DB2", "Derby", "HSQLDB", "MSSQLServer", "MariaDB", "MySQL", "Oracle", "PostgreSQL"}, value)
	case "tcpKeepAlive", "sendStringParametersAsUnicode", "useUnicode", "allowPublicKeyRetrieval", "tinyInt1isBit", "useServerPrepStmts", "rewriteBatchedStatements", "foreign_keys", "compress":
		return value == "true" || value == "false"
	case "threadPoolSize":
		n, err := strconv.ParseUint(value, 10, 8)
		return err == nil && n > 0 && n <= 16
	case "defaultRowPrefetch", "fetchSize":
		n, err := strconv.ParseUint(value, 10, 16)
		return err == nil && n > 0 && n <= 1000
	default: // Timeouts and prepareThreshold are non-negative Java integers.
		_, err := strconv.ParseUint(value, 10, 31)
		return err == nil
	}
}

func reservedOption(lower string) bool {
	key := optionPunctuation.Replace(lower)
	return slices.Contains(templates.ReservedOptions, key) ||
		slices.ContainsFunc(templates.ReservedOptionPrefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) }) ||
		slices.ContainsFunc(templates.ReservedOptionSuffixes, func(suffix string) bool { return strings.HasSuffix(key, suffix) })
}

// Profiles and the executor use the same checks. The catalog suggests names,
// but a driver can also accept vendor properties unknown to this version.
func ValidateOptions(driver Driver, options map[string]string) error {
	_, err := connectionOptions(driver, options)
	return err
}

func connectionOptions(driver Driver, options map[string]string) (map[string]string, error) {
	if len(options) == 0 {
		return nil, nil
	}
	if NativeEngine(driver.Engine) {
		return nil, errors.New("内置客户端不接受 JDBC 参数")
	}
	if len(options) > 128 { // DbSession reads at most 128 Properties.
		return nil, errors.New("JDBC 参数不能超过 128 个")
	}
	names := optionNames(driver)
	props := make(map[string]string, len(options))
	seen := make(map[string]bool, len(options))
	for name, value := range options {
		if !optionName.MatchString(name) {
			return nil, errors.New("JDBC 参数名称无效")
		}
		lower := strings.ToLower(name)
		if reservedOption(lower) {
			return nil, fmt.Errorf("不能通过额外参数设置 %s", name)
		}
		if seen[lower] {
			return nil, fmt.Errorf("请移除重复的 JDBC 参数 %s", name)
		}
		seen[lower] = true
		known := slices.IndexFunc(names, func(key string) bool { return strings.EqualFold(key, name) })
		if known >= 0 {
			name = names[known]
		}
		if len(value) == 0 || len(value) > 512 || strings.TrimSpace(value) != value ||
			strings.IndexFunc(value, unicode.IsControl) >= 0 || strings.Contains(value, ";") ||
			(known >= 0 && !validOption(name, value)) {
			return nil, fmt.Errorf("JDBC 参数 %s 的值无效", name)
		}
		props[name] = value
	}
	return props, nil
}

// JDBCConnection keeps validated preferences in the JDBC Properties object.
// Hive reads fetchSize as a URL session variable only. Insert the bounded
// decimal value before the final TLS flag checked by the worker.
func JDBCConnection(driver Driver, host string, port int, database string, ssl bool, options map[string]string) (string, map[string]string, error) {
	props, err := connectionOptions(driver, options)
	if err != nil {
		return "", nil, err
	}
	url, err := JDBCURL(driver, host, port, database, ssl)
	if err != nil {
		return "", nil, err
	}
	if templates.byID[driver.Engine].Protocol == "hive" && props["fetchSize"] != "" {
		url = strings.Replace(url, ";ssl=", ";fetchSize="+props["fetchSize"]+";ssl=", 1)
		delete(props, "fetchSize")
	}
	return url, props, nil
}
