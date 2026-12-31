package dbworker

import (
	"regexp"
	"strconv"
	"strings"
)

var mysqlViewVersion = regexp.MustCompile(`^([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})([-+ .]|$)`)

// VIEW_TABLE_USAGE was introduced in MySQL 8.0.13. Do not probe the server
// at connection time, or trust another product's MySQL compatibility banner.
func supportsViewSources(engine, version string) bool {
	if engine != "mysql" {
		return false
	}
	v := strings.ToLower(strings.TrimSpace(version))
	for _, other := range []string{"mariadb", "tidb", "starrocks", "doris", "oceanbase", "selectdb", "vitess"} {
		if strings.Contains(v, other) {
			return false
		}
	}
	matches := mysqlViewVersion.FindStringSubmatch(v)
	if matches == nil {
		return false
	}
	major, _ := strconv.Atoi(matches[1])
	minor, _ := strconv.Atoi(matches[2])
	patch, _ := strconv.Atoi(matches[3])
	return major > 8 || major == 8 && (minor > 0 || patch >= 13)
}
