// Command xhttp-node 是 NodeLink 子节点 Agent。
//
// 它主动连接主节点的 TCP 端口（默认 9091），使用通讯密钥完成 Noise
// 握手，然后接收 OPEN/DATA/CLOSE 帧，在本机拨号目标并转发原始字节。
//
// 子节点不解析 VLESS/XHTTP，不保存用户信息；用户认证与流量统计都在主节点。
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/Atticus6/xhttp-node/internal/link"
)

var version = "dev"

func main() {
	var (
		master       = flag.String("master", env("NODE_MASTER", ""), "主节点 TCP 地址，例如 node.example.com:9091")
		nodeID       = flag.String("id", env("NODE_ID", ""), "节点 ID，由主节点后台生成")
		name         = flag.String("name", env("NODE_NAME", ""), "节点名称，默认使用主机名")
		keyText      = flag.String("key", "", "通讯密钥（建议使用 NODE_KEY 环境变量）")
		allowPrivate = flag.Bool("allow-private", envBool("NODE_ALLOW_PRIVATE", false), "允许访问内网/回环目标")
		maxSessions  = flag.Int("max-sessions", envInt("NODE_MAX_SESSIONS", 256), "最大并发会话数")
		showVersion  = flag.Bool("version", false, "显示版本")
	)
	flag.Parse()

	if *showVersion {
		fmt.Println("xhttp-node", version)
		return
	}
	keyValue := *keyText
	if keyValue == "" {
		keyValue = os.Getenv("NODE_KEY")
	}
	if keyValue == "" {
		if path := strings.TrimSpace(os.Getenv("NODE_KEY_FILE")); path != "" {
			data, err := os.ReadFile(path)
			if err != nil {
				fmt.Fprintln(os.Stderr, "读取 NODE_KEY_FILE 失败:", err)
				os.Exit(2)
			}
			keyValue = string(data)
		}
	}
	key, err := link.DecodeKey(keyValue)
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		flag.Usage()
		os.Exit(2)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	agent, err := link.NewAgent(link.Config{
		Master:       strings.TrimSpace(*master),
		NodeID:       strings.TrimSpace(*nodeID),
		Name:         strings.TrimSpace(*name),
		Key:          key,
		AgentVersion: version,
		AllowPrivate: *allowPrivate,
		MaxSessions:  *maxSessions,
	}, logger)
	if err != nil {
		fmt.Fprintln(os.Stderr, "配置错误:", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger.Info("xhttp-node 启动", "version", version, "node", *nodeID, "master", *master)
	if err := agent.Run(ctx); err != nil {
		logger.Error("xhttp-node 退出", "error", err)
		os.Exit(1)
	}
	logger.Info("xhttp-node 已退出")
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}
