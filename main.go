package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func startupBanner() {
	cfg := loadConfig()
	sch := cfg.Schedule
	info := accountsSummary()
	enabledCh := []string{}
	channels := asMap(cfg.Notify["channels"])
	for name, raw := range channels {
		if asBool(asMap(raw)["enabled"]) {
			enabledCh = append(enabledCh, channelNames[name])
		}
	}
	line := "===================================================="
	fmt.Println(line)
	fmt.Println("WorkBuddy 签到控制台已启动 (Go)")
	fmt.Printf("数据目录：%s\n", DATA_DIR)
	if asInt(info["count"], 0) > 0 {
		fmt.Printf("登录凭据：%s\n", asString(info["format"]))
		if asInt(info["paused"], 0) > 0 {
			fmt.Printf("暂停签到：%d 个账号\n", asInt(info["paused"], 0))
		}
	} else {
		fmt.Println("登录凭据：缺失，请在网页扫码登录或导入")
	}
	if cfg.PasswordHash != "" {
		fmt.Println("访问密码：已设置")
	} else {
		fmt.Println("访问密码：未设置，首次访问需初始化")
	}
	fmt.Printf("定时任务：每日 %s %s，轮询 %d 小时 %s\n",
		sch.DailyTime, boolCN(sch.DailyEnabled), sch.PollIntervalHours, boolCN(sch.PollEnabled))
	fmt.Printf("通知推送：%s，已启用通道 %s\n", boolCN(asBool(cfg.Notify["enabled"])), joinOrNone(enabledCh))
	fmt.Printf("监听端口：%s\n", WEB_PORT)
	if LOG_RETENTION_DAYS > 0 {
		fmt.Printf("日志保留：%d 天\n", LOG_RETENTION_DAYS)
	} else {
		fmt.Println("日志保留：不清理")
	}
	fmt.Println(line)
}

func boolCN(v bool) string {
	if v {
		return "开启"
	}
	return "关闭"
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "无"
	}
	return joinStrings(items, "、")
}

func joinStrings(items []string, sep string) string {
	result := ""
	for i, s := range items {
		if i > 0 {
			result += sep
		}
		result += s
	}
	return result
}

func main() {
	ensureDirs()
	// 首次启动生成配置
	_ = loadConfig()
	// 把旧的散落凭据收编进账号清单：以后扫码或导入的凭据本身就是账号。
	adoptLooseCredentials()
	cleanupLogs(LOG_RETENTION_DAYS)

	s := newServer()
	httpServer := &http.Server{
		Addr:              "0.0.0.0:" + WEB_PORT,
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go schedulerWorker()
	startupBanner()

	go func() {
		log.Printf("WorkBuddy 签到控制台监听 %s", httpServer.Addr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP 服务异常退出: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh
	fmt.Println("收到退出信号，正在关闭")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
	fmt.Println("已退出")
}
