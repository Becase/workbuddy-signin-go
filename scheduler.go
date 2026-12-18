package main

import (
	"fmt"
	"time"
)

func schedulerWorker() {
	time.Sleep(3 * time.Second)
	lastCleanup := ""
	for {
		func() {
			defer func() { _ = recover() }()
			cfg := loadConfig()
			sch := cfg.Schedule
			now := localNow()
			state := loadState()

			today := now.Format("2006-01-02")
			if lastCleanup != today {
				if dropped := cleanupLogs(LOG_RETENTION_DAYS); dropped > 0 {
					fmt.Printf("[定时] 清理过期日志 %d 份\n", dropped)
				}
				lastCleanup = today
			}

			path, _ := findAuthFile()
			if path == "" {
				time.Sleep(20 * time.Second)
				return
			}

			if sch.DailyEnabled && state.LastDaily != today {
				h, m, ok := parseHHMM(sch.DailyTime)
				if !ok {
					h, m = 0, 5
				}
				if now.Hour() > h || (now.Hour() == h && now.Minute() >= m) {
					fmt.Printf("[定时] 每日签到触发 %s\n", stampStr())
					runSigninTask("auto", "", "schedule-daily")
					state.LastDaily = today
					state.LastPoll = float64(time.Now().Unix())
					saveState(state)
				}
			}

			interval := sch.PollIntervalHours
			if interval < 1 {
				interval = 4
			}
			if sch.PollEnabled && float64(time.Now().Unix())-state.LastPoll >= float64(interval*3600) {
				fmt.Printf("[定时] 轮询补签触发 %s\n", stampStr())
				runSigninTask("silent-poll", "", "schedule-poll")
				state.LastPoll = float64(time.Now().Unix())
				saveState(state)
			}
		}()
		time.Sleep(20 * time.Second)
	}
}
