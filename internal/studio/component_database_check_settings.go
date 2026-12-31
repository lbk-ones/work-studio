package studio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gogf/gf/v2/database/gdb"
)

const (
	databaseCheckComponent = "database-check"
	databaseCheckVersion   = "1.0.0"
	databaseCheckMaxRows   = 10000
	databaseCheckFields    = 32
)

var (
	databaseCheckName   = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}\p{M}_$]*$`)
	databaseCheckLength = regexp.MustCompile(`^(char|varchar|timestamp|datetime|decimal)\(([0-9]{1,5})(?:,([0-9]{1,2}))?\)$`)
	databaseCheckScalar = regexp.MustCompile(`^(?:(?:char|varchar)\([0-9]+\)|decimal\([0-9]+(?:,-?[0-9]+)?\)(?: unsigned)?(?: zerofill)?)$`)
	databaseCheckMyInt  = regexp.MustCompile(`^(tinyint|smallint|int|bigint)(?:\([0-9]+\))?( unsigned)?$`)
	databaseCheckTime   = regexp.MustCompile(`^(?:time|timestamp|datetime)(?:\([0-6]\))?$`)
	databaseCheckLimit  = regexp.MustCompile(`^(0|[1-9][0-9]{0,4})$`)
	errCheckLocal       = errors.New("数据库校验仅限本机构建，数据库连接可以使用已授权的 Agent")
	errCheckScope       = errors.New("请在校验步骤中选择项目及数据库环境")
	errCheckAuth        = errors.New("当前项目或流水线版本未获数据库环境授权，请在项目中核对环境并授权当前版本")
	errCheckIdentity    = errors.New("数据库环境、连接或流水线版本已变化，请重新授权并预览")
)

type databaseCheckField struct {
	name string
	typ  string
}
type databaseRequirements struct {
	projectID        string
	environmentID    string
	table            string
	fields           []databaseCheckField
	minimum, maximum int
}

func databaseCheckIdentifier(value string) bool {
	return len(value) <= 256 && utf8.RuneCountInString(value) <= 64 && databaseCheckName.MatchString(value)
}

func canonicalCheckType(value string) string {
	typ := strings.ToLower(strings.Join(strings.Fields(value), " "))
	typ = strings.ReplaceAll(typ, ", ", ",")
	typ = strings.ReplaceAll(typ, "character varying", "varchar")
	typ = strings.ReplaceAll(typ, "character(", "char(")
	typ = strings.ReplaceAll(typ, "numeric", "decimal")
	switch typ {
	case "int", "int4":
		return "integer"
	case "int unsigned":
		return "integer unsigned"
	case "int8":
		return "bigint"
	case "int2":
		return "smallint"
	case "bool":
		return "boolean"
	case "timestamp with time zone":
		return "timestamptz"
	case "double precision":
		return "double"
	}
	if strings.HasPrefix(typ, "time") {
		typ = strings.TrimSuffix(typ, " without time zone")
	}
	return typ
}

// This vocabulary is shared by assertions and nullable-column suggestions.
// Values never become query text. Every possible DDL type is parsed here.
func validCheckType(typ, engine string) bool {
	switch typ {
	case "", "smallint", "integer", "bigint", "boolean", "varchar", "char", "text", "timestamp", "date", "time", "decimal", "json", "real", "double":
		return true
	case "datetime", "tinyint", "blob", "tinyint unsigned", "smallint unsigned", "integer unsigned", "bigint unsigned":
		return engine != "postgresql"
	case "jsonb", "uuid", "bytea", "timestamptz":
		return engine != "mysql"
	}
	match := databaseCheckLength.FindStringSubmatch(typ)
	if match == nil {
		return false
	}
	n, err := strconv.Atoi(match[2])
	if err != nil || strconv.Itoa(n) != match[2] || match[1] != "decimal" && match[3] != "" {
		return false
	}
	switch match[1] {
	case "char":
		return n >= 1 && n <= 255
	case "varchar":
		return n >= 1 && n <= 16383
	case "timestamp", "datetime":
		return n <= 6 && (match[1] == "timestamp" || engine != "postgresql")
	case "decimal":
		scale, err := strconv.Atoi(match[3])
		return n >= 1 && n <= 65 && err == nil && strconv.Itoa(scale) == match[3] && scale <= min(n, 30)
	}
	return false
}
func parseCheckSettings(settings map[string]string, engine string) (databaseRequirements, error) {
	var spec databaseRequirements
	for key, v := range settings {
		switch key {
		case "projectId", "environmentId", "table", "columns", "minRows", "maxRows":
		default:
			return spec, errors.New("数据库校验不接受 SQL、变量或其他自定义选项")
		}
		if len(v) > 8192 || !utf8.ValidString(v) || strings.Contains(v, "${") || strings.ContainsRune(v, 0) {
			return spec, errors.New("数据库校验只接受有限长度的固定配置")
		}
	}
	spec.projectID, spec.environmentID = settings["projectId"], settings["environmentId"]
	if !validID(spec.projectID) || !validID(spec.environmentID) {
		return spec, errCheckScope
	}
	spec.table = strings.TrimSpace(settings["table"])
	if spec.table != "" && !databaseCheckIdentifier(spec.table) {
		return spec, errors.New("请填写单个基础表名，不带引号或库名前缀")
	}
	if engine == "postgresql" && len(spec.table) > 63 {
		return spec, errors.New("PostgreSQL 校验表名最多 63 字节")
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(settings["columns"], "\n") {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		field := databaseCheckField{name: words[0], typ: canonicalCheckType(strings.Join(words[1:], " "))}
		if engine == "postgresql" && len(field.name) > 63 {
			return spec, errors.New("PostgreSQL 校验字段名最多 63 字节")
		}
		if len(spec.fields) >= databaseCheckFields || seen[field.name] || !databaseCheckIdentifier(field.name) {
			return spec, errors.New("请逐行填写有效且不重复的字段名，最多 32 个")
		}
		if !validCheckType(field.typ, engine) {
			return spec, fmt.Errorf("字段 %s 的类型不受支持，请按当前引擎选择常规类型或只填写字段名", field.name)
		}
		seen[field.name] = true
		spec.fields = append(spec.fields, field)
	}
	for _, item := range []struct {
		name string
		dest *int
	}{{"minRows", &spec.minimum}, {"maxRows", &spec.maximum}} {
		value := strings.TrimSpace(settings[item.name])
		*item.dest = -1
		if value == "" {
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil || !databaseCheckLimit.MatchString(value) || n > databaseCheckMaxRows {
			return spec, errors.New("行数阈值需为 0 至 10000 的整数")
		}
		*item.dest = n
	}
	if spec.maximum >= 0 && spec.minimum > spec.maximum {
		return spec, errors.New("最少行数不能大于最多行数")
	}
	if spec.table == "" && (len(spec.fields) > 0 || spec.minimum >= 0 || spec.maximum >= 0) {
		return spec, errors.New("字段及行数校验需要指定基础表")
	}
	return spec, nil
}

func (spec databaseRequirements) settings() map[string]string {
	fields := make([]string, 0, len(spec.fields))
	for _, field := range spec.fields {
		fields = append(fields, strings.TrimSpace(field.name+" "+field.typ))
	}
	out := map[string]string{"projectId": spec.projectID, "environmentId": spec.environmentID, "table": spec.table, "columns": strings.Join(fields, "\n")}
	if spec.minimum >= 0 {
		out["minRows"] = strconv.Itoa(spec.minimum)
	}
	if spec.maximum >= 0 {
		out["maxRows"] = strconv.Itoa(spec.maximum)
	}
	return out
}
func (spec databaseRequirements) describe() string {
	if spec.table == "" {
		return "连接及范围可见性"
	}
	items := []string{"基础表 " + spec.table}
	if len(spec.fields) > 0 {
		items = append(items, "必需字段 "+strings.ReplaceAll(spec.settings()["columns"], "\n", "、"))
	}
	if spec.minimum >= 0 {
		items = append(items, fmt.Sprintf("行数 ≥ %d", spec.minimum))
	}
	if spec.maximum >= 0 {
		items = append(items, fmt.Sprintf("行数 ≤ %d", spec.maximum))
	}
	return strings.Join(items, " · ")
}
func (f databaseCheckField) matches(engine, actual, namespace string) bool {
	if f.typ == "" {
		return true
	}
	if engine == "postgresql" && namespace != "pg_catalog" {
		return false
	}
	if engine == "mysql" {
		actual = strings.ToLower(actual)
		if f.typ == "boolean" && actual == "tinyint(1)" {
			return true
		}
		if m := databaseCheckMyInt.FindStringSubmatch(actual); m != nil {
			actual = m[1] + m[2]
		}
	}
	if engine == "postgresql" {
		if base, ok := strings.CutSuffix(actual, " with time zone"); ok && strings.HasPrefix(base, "timestamp(") && databaseCheckTime.MatchString(base) {
			return f.typ == "timestamptz"
		}
	}
	actual = canonicalCheckType(actual)
	if actual == f.typ {
		return true
	}
	switch f.typ {
	case "varchar", "char", "decimal":
		// pg_catalog.format_type also returns e.g. varchar(12)[].
		// An unqualified scalar family may omit precision, never array rank.
		return strings.HasPrefix(actual, f.typ+"(") && databaseCheckScalar.MatchString(actual)
	case "time", "timestamp", "datetime":
		return strings.HasPrefix(actual, f.typ+"(") && databaseCheckTime.MatchString(actual)
	}
	return false
}
func (f databaseCheckField) suggestedType(engine string) string {
	if !validCheckType(f.typ, engine) {
		return ""
	}
	switch f.typ {
	case "", "char", "varchar", "decimal":
		return ""
	case "double":
		if engine == "postgresql" {
			return "DOUBLE PRECISION"
		}
	case "real":
		if engine == "mysql" {
			return ""
		}
	}
	return strings.ToUpper(f.typ)
}

// A new version can be edited before its grant is issued. It must still
// reference real environments belonging to its project. The owner's identity
// comes from the saved relation, never from caller-supplied Pipeline.ProjectID.
func checkPipelineEnvironments(tx gdb.TX, pipe *Pipeline, owner string) error {
	var project string
	var environments map[string]bool
	for _, stage := range pipe.Stages {
		for _, step := range stage.Steps {
			for _, s := range []*Step{&step, step.Post} {
				if s == nil || s.Component != databaseCheckComponent {
					continue
				}
				if pipe.Worker != nil && pipe.Worker.remote() || s.Local || step.Local {
					return errCheckLocal
				}
				if environments == nil {
					project = s.Settings["projectId"]
					environments = make(map[string]bool)
				} else if project != s.Settings["projectId"] {
					return errors.New("同一流水线的数据库校验只能属于同一项目")
				}
				environments[s.Settings["environmentId"]] = true
			}
		}
	}
	if len(environments) == 0 {
		return nil
	}
	if pipe.ID != "" {
		found, err := tx.GetValue("SELECT project_id FROM project_pipeline WHERE pipeline_id=?", pipe.ID)
		if err != nil {
			return err
		}
		owner = found.String()
	}
	if owner != "" && project != owner {
		return errors.New("数据库环境必须属于该流水线的项目")
	}
	for env := range environments {
		visible, err := tx.GetValue("SELECT 1 FROM database_environment WHERE id=? AND project_id=?", env, project)
		if err != nil {
			return err
		}
		if visible.Int() != 1 {
			return errors.New("请先保存项目，并选择此项目中有效的数据库环境")
		}
	}
	return nil
}

// Only a current, stored definition can consume a grant. Replaying a
// historical execution must not allow an older definition to run after a
// different backup recreated the same pipeline ID and version.
func (s *Studio) verifyDatabaseCheckSnapshot(ctx context.Context, pipe Pipeline) error {
	for _, stage := range pipe.Stages {
		for _, step := range stage.Steps {
			if step.Component != databaseCheckComponent && (step.Post == nil || step.Post.Component != databaseCheckComponent) {
				continue
			}
			value, err := s.db.GetValue(ctx, `SELECT pv.definition FROM pipeline_version pv
				JOIN pipeline p ON p.id=pv.id AND p.version=pv.version WHERE p.id=? AND p.version=?`, pipe.ID, pipe.Version)
			var current Pipeline
			if err != nil || json.Unmarshal(value.Bytes(), &current) != nil {
				return errCheckIdentity
			}
			current.TagID = pipelineTagID(current.TagID)
			if !reflect.DeepEqual(pipe, current) {
				return errCheckIdentity
			}
			return nil
		}
	}
	return nil
}

func revokeDatabasePipeline(tx gdb.TX, pipelineID string) error {
	if pipelineID == "" {
		return nil
	}
	rows, err := tx.GetAll("SELECT id FROM database_environment WHERE json_extract(record, '$.pipelineId')=?", pipelineID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		revision := id()
		if _, err := tx.Exec(`UPDATE database_environment SET revision=?,
			record=json_set(record,'$.revision',?,'$.pipelineId','','$.pipelineVersion',0) WHERE id=?`, revision, revision, row["id"].String()); err != nil {
			return err
		}
	}
	return nil
}
