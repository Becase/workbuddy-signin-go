package main

import (
	"fmt"
	"time"
)

// nextScheduleText 根据调度配置与运行状态推算下一次实际触发时间，
// 供仪表盘展示具体的「下次执行」，而不是笼统的规则描述。
func nextScheduleText(sch ScheduleConfig, st *AppState, now time.Time) string {
	type candidate struct {
		at    time.Time
		label string
	}
	var cs []candidate

	if sch.DailyEnabled {
		h, m, ok := parseHHMM(sch.DailyTime)
		if !ok {
			h, m = 0, 5
		}
		daily := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
		// 今天已跑过，或今天的点已经过去，就顺延到明天。
		if st.LastDaily == now.Format("2006-01-02") || !daily.After(now) {
			daily = daily.AddDate(0, 0, 1)
		}
		cs = append(cs, candidate{daily, "每日签到"})
	}

	if sch.PollEnabled {
		interval := sch.PollIntervalHours
		if interval < 1 {
			interval = 4
		}
		last := time.Unix(int64(st.LastPoll), 0).In(now.Location())
		poll := last.Add(time.Duration(interval) * time.Hour)
		if !poll.After(now) {
			// 已经到点：调度线程每 20 秒检查一次，很快就会触发。
			poll = now
		}
		cs = append(cs, candidate{poll, "轮询补签"})
	}

	if len(cs) == 0 {
		return "未启用"
	}
	best := cs[0]
	for _, c := range cs[1:] {
		if c.at.Before(best.at) {
			best = c
		}
	}
	return best.at.Format("2006-01-02 15:04:05") + " " + best.label
}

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

			if !hasRunnableAccounts() {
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
