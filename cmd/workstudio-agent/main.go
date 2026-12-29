package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"work-studio/internal/agentruntime"
	"work-studio/internal/agentwire"
)

// version 是 Agent 上报和 -version 输出的版本号。发布构建通过链接参数覆盖默认值。
var version = "0.1.0"

// main 区分 Agent 主进程和负责监管构建子进程的辅助进程。
func main() {
	// 辅助进程直接返回构建命令的退出码，无需加载 Agent 配置或启动监听。
	if len(os.Args) == 2 && os.Args[1] == agentruntime.SupervisorArgument {
		os.Exit(agentruntime.SuperviseProcess())
	}
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

// run 解析启动参数、加载配置，并管理 Agent 的启动和退出。
func run(args []string) error {
	flags := flag.NewFlagSet("workstudio-agent", flag.ExitOnError)
	root := flags.String("home", os.Getenv("WORK_STUDIO_AGENT_HOME"), "Agent data directory (default: <user config>/WorkStudioAgent)")
	configPath := flags.String("config", "", "Configuration file (default: <home>/agent.json)")
	service := flags.Bool("service", false, "Run under Windows Service Control Manager")
	showVersion := flags.Bool("version", false, "Print Agent version")
	flags.Parse(args)
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	// systemd 系统服务可能没有 HOME。仅在参数和环境变量均未指定目录时读取用户配置目录。
	if *root == "" {
		userConfig, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("set --home or WORK_STUDIO_AGENT_HOME: %w", err)
		}
		*root = filepath.Join(userConfig, "WorkStudioAgent")
	}
	if *configPath == "" {
		*configPath = filepath.Join(*root, "agent.json")
	}
	var config agentruntime.Config
	if err := agentwire.ReadJSON(*configPath, &config); err != nil {
		return fmt.Errorf("read Agent configuration: %w", err)
	}
	config.ConfigPath = *configPath
	// 让 Agent 的构建命令由独立辅助进程监管，以便取消时处理整个进程树。
	config.SuperviseProcesses = true
	if password, ok := os.LookupEnv("WORK_STUDIO_AGENT_PASSWORD"); ok {
		// 环境变量仅覆盖顶层 agentId 对应的口令。读取后清除，避免被构建子进程继承。
		if config.AgentID != "" {
			config.Password = password
		}
		if err := os.Unsetenv("WORK_STUDIO_AGENT_PASSWORD"); err != nil {
			return err
		}
	}
	// ctx 控制 Agent 的生命周期，停止信号由服务管理器或系统信号处理器传入。
	start := func(ctx context.Context) error {
		agent, err := agentruntime.Open(*root, version, config)
		if err != nil {
			return err
		}
		defer agent.Close()
		return agent.Run(ctx)
	}
	if *service {
		return runService(start)
	}
	// 普通进程接收中断和 SIGTERM，供前台运行、systemd 和 launchd 停止 Agent。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return start(ctx)
}
