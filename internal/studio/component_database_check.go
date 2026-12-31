package studio

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"
)

type componentDatabaseCheck struct{}

func init() {
	stepComponents.register(componentRegistration{
		definition: Component{ID: databaseCheckComponent, Name: "数据库校验", Category: "数据库", Version: databaseCheckVersion,
			Description: "在本机构建中使用项目单独授权的只读环境，核对 MySQL 或 PostgreSQL 连接、表、字段及行数范围。只展示变更建议。"},
		handler: componentDatabaseCheck{}, order: 130,
	})
}
func (componentDatabaseCheck) normalize(_ *Studio, step *Step) error {
	if step.Local {
		return errCheckLocal
	}
	if step.CredentialID != "" || step.Command != "" || len(step.Args) > 0 || step.Pattern != "" || step.ToolVersion != "" || step.WorkDir != "" {
		return errors.New("数据库校验不接受命令、脚本、工作目录或凭据")
	}
	if step.Timeout < 0 || step.Timeout > 120 {
		return errors.New("数据库校验最多 120 秒")
	}
	if step.Timeout == 0 {
		step.Timeout = 30
	}
	spec, err := parseCheckSettings(step.Settings, "")
	if err != nil {
		return err
	}
	step.Settings = spec.settings()
	return nil
}
func (spec databaseRequirements) allows(e DatabaseEnvironment, project string, pipe Pipeline) bool {
	return validID(project) && project == spec.projectID && e.ProjectID == project && e.ID == spec.environmentID &&
		validID(pipe.ID) && pipe.ID == e.PipelineID && pipe.Version > 0 && e.PipelineVersion == pipe.Version && e.Revision != "" && e.Problem == "" &&
		(e.Engine == "mysql" || e.Engine == "postgresql") && environmentName(e.Scope, 256)
}
func (spec databaseRequirements) confirmed(e DatabaseEnvironment) map[string]string {
	config := spec.settings()
	config["revision"] = e.Revision
	config["environment"] = e.Name
	config["stage"] = e.Stage
	config["engine"] = e.Engine
	config["scope"] = e.Scope
	config["production"] = strconv.FormatBool(e.Production)
	return config
}
func (component componentDatabaseCheck) plan(p componentPlan, step Step, planned *PlannedStep) error {
	if p.remote {
		return errCheckLocal
	}
	if err := component.normalize(p.studio, &step); err != nil {
		return err
	}
	if p.projectID != step.Settings["projectId"] || !validID(p.projectID) {
		return errors.New("数据库校验必须从指定项目运行，不能独立执行或切换项目")
	}
	ctx := p.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	e, err := p.studio.databasePipelineEnvironment(ctx, p.projectID, step.Settings["environmentId"], p.pipeline.ID)
	if err != nil {
		return errCheckAuth
	}
	spec, err := parseCheckSettings(step.Settings, e.Engine)
	if err != nil {
		return err
	}
	if !spec.allows(e, p.projectID, p.pipeline) {
		return errCheckAuth
	}
	planned.Settings = spec.confirmed(e)
	planned.Timeout = step.Timeout
	planned.Detail = fmt.Sprintf("%s · %s / %s · 授权 v%d · 最长 %d 秒\n%s", e.Name, e.Engine, e.Scope, e.PipelineVersion, step.Timeout, spec.describe())
	return nil
}
func checkPlanRequirements(settings map[string]string) (databaseRequirements, error) {
	source := maps.Clone(settings)
	for _, k := range []string{"revision", "environment", "stage", "engine", "scope", "production"} {
		delete(source, k)
	}
	return parseCheckSettings(source, settings["engine"])
}

func (componentDatabaseCheck) execute(ctx context.Context, in stepExecution) error {
	start := time.Now()
	settings := in.step.Settings
	spec, err := checkPlanRequirements(settings)
	if err != nil || in.plan.Worker.remote() || in.plan.AgentID != "" || in.run.AgentID != "" ||
		in.step.Component != databaseCheckComponent || in.step.Local || in.step.Version != databaseCheckVersion ||
		in.run.ProjectID != in.plan.Project.ID || spec.projectID != in.plan.Project.ID || in.run.Version != in.plan.Pipeline.Version ||
		!validID(in.run.ID) || settings["revision"] == "" {
		return errCheckIdentity
	}
	out := DatabaseCheckResult{Environment: settings["environment"], Stage: settings["stage"], Production: settings["production"] == "true",
		Engine: settings["engine"], Scope: settings["scope"], Table: spec.table}
	failure := in.studio.runDatabaseCheck(ctx, spec, settings, in.plan.Pipeline, &out)
	status := Succeeded
	switch {
	case ctx.Err() != nil:
		status = cancelled(ctx)
		out.Review, out.Summary = "cancelled", "数据库校验已取消"
		if status == TimedOut {
			out.Review, out.Summary = "timeout", "数据库校验已超时"
		}
		failure = ctx.Err()
	case failure != nil:
		status = Failed
		out.Review, out.Summary = "blocked", failure.Error()
	case out.Review != "passed":
		status = Failed
		failure = errors.New(out.Summary)
	}
	if out.Review != "required" {
		out.Missing, out.Mismatched, out.Suggestions = nil, nil, nil
	}
	// A cancelled step must leave a release event too. Never copy inspection
	// rows, SQL, driver messages or connection settings into the timeline.
	auditCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	auditErr := in.studio.recordDatabaseRelease(auditCtx, DatabaseReleaseEvent{
		EnvironmentID: spec.environmentID, ProjectID: spec.projectID, ExecutionID: in.run.ID, PipelineID: in.plan.Pipeline.ID,
		Status: status, Summary: out.Summary, ElapsedMS: time.Since(start).Milliseconds(), Revision: settings["revision"],
	})
	stop()
	if auditErr != nil {
		out.Summary += "。未能登记项目发布时间线"
		if failure == nil {
			out.Review = "blocked"
			failure = errors.New(out.Summary)
		}
	}
	if in.result != nil {
		in.result.DatabaseCheck = &out
	}
	if in.output != nil {
		in.output.Note("数据库校验 · %s", out.Summary)
	}
	return failure
}

func (s *Studio) runDatabaseCheck(ctx context.Context, spec databaseRequirements, settings map[string]string, pipe Pipeline, out *DatabaseCheckResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	matches := func(e DatabaseEnvironment) bool {
		return spec.allows(e, spec.projectID, pipe) && maps.Equal(settings, spec.confirmed(e))
	}
	authorized := func(ctx context.Context) bool {
		e, err := s.databasePipelineEnvironment(ctx, spec.projectID, spec.environmentID, pipe.ID)
		return err == nil && matches(e)
	}
	// Verify the granted version before opening a socket. An old snapshot
	// must never acquire a session on behalf of a newly authorized version.
	if !authorized(ctx) {
		return errCheckIdentity
	}
	e, conn, err := s.openDatabasePipelineEnvironment(ctx, spec.projectID, spec.environmentID, pipe.ID, settings["revision"])
	if err != nil {
		if errors.Is(err, errEnvironmentChanged) {
			return errCheckIdentity
		}
		return errCheckQuery
	}
	// A failed Agent response may echo a different session ID. Only
	// successful opens have confirmed ownership of the read-only handle.
	if conn.SessionID != "" {
		defer s.closeEnvironmentSession(conn.SessionID)
	}
	if !matches(e) {
		return errCheckIdentity
	}
	engine, err := s.databaseInspectionEngine(conn.SessionID)
	if err != nil || engine != e.Engine || !validEnvironmentSession(conn, conn.SessionID) || e.Engine == "mysql" && conn.Catalog != e.Scope {
		return errCheckSession
	}
	read := environmentRead{check: &e}.reader(s)
	reader := databaseCheckReader{engine: e.Engine, scope: e.Scope, session: conn.SessionID, run: read, authorized: authorized}
	if _, err = reader.call(ctx, "beginSnapshot", "", 0, 1); err != nil {
		return err
	}
	failure := reader.inspect(ctx, spec, out)
	stopCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	_, rollback := reader.call(stopCtx, "rollback", "", 0, 1)
	stop()
	if failure != nil {
		return failure
	}
	if rollback != nil {
		return errCheckSession
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !authorized(ctx) {
		return errCheckIdentity
	}
	return nil
}
