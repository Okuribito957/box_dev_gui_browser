// BoxBrowser 是 Box 的图形化浏览工具（Windows，纯 Go，单个 exe）。
//
// 入口流程：加载设置 → 打开日志 → 创建主窗口 → 消息循环。设计见 design.md。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/lxn/walk"

	"boxbrowser/internal/config"
	"boxbrowser/internal/logx"
	"boxbrowser/internal/marks"
	"boxbrowser/internal/ui"
)

func main() {
	os.Exit(run())
}

func run() (code int) {
	dir, err := config.Dir()
	if err != nil {
		fatal(err.Error())
		return 1
	}
	settingsPath := filepath.Join(dir, "settings.json")
	logDir := filepath.Join(dir, "logs")

	// 日志打不开不影响使用：logx 对 nil 的 Logger 是安全的
	log, _ := logx.Open(filepath.Join(logDir, "app.log"))
	defer log.Close()
	// 审计日志：每次上传/删除一行（设计文档 §9.2）
	audit, _ := logx.Open(filepath.Join(logDir, "audit.log"))
	defer audit.Close()

	// 未预期的 panic 记入日志后再提示，避免窗口无声消失
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic: %v\n%s", r, debug.Stack())
			fatal(fmt.Sprintf("程序遇到未预期的错误，即将退出。\n\n%v\n\n详细信息已写入日志:\n%s", r, logDir))
			code = 2
		}
	}()

	// 文件不存在时得到默认设置；文件损坏时也得到默认设置，同时把错误交给界面提示
	settings, loadErr := config.Load(settingsPath)
	log.Printf("启动，设置文件 %s，连接配置 %d 个", settingsPath, len(settings.Profiles))

	// 本地标记（备注、收藏，二期设计 §3）：单独的 marks.json，读不了或损坏时也照常启动，问题交给界面提示
	marksStore, marksReport := marks.Open(filepath.Join(dir, "marks.json"))
	log.Printf("本地标记 %s：%d 项%s", marksStore.Path(), marksStore.Len(), marksLoadNote(marksStore, marksReport))

	// 诊断用：设置环境变量 BOXBROWSER_MEMSTATS=1 后，定期把 Go 运行时的内存统计写入日志
	if os.Getenv("BOXBROWSER_MEMSTATS") == "1" {
		go logMemStats(log)
	}

	err = ui.Run(ui.Options{
		Settings:     settings,
		SettingsPath: settingsPath,
		SettingsErr:  loadErr,
		Marks:        marksStore,
		MarksReport:  marksReport,
		LogDir:       logDir,
		Log:          log,
		Audit:        audit,
	})
	if err != nil {
		log.Printf("退出时出错: %v", err)
		fatal(err.Error())
		return 1
	}
	log.Printf("正常退出")
	return 0
}

func logMemStats(log *logx.Logger) {
	const mb = 1 << 20
	for _, wait := range []time.Duration{3 * time.Second, 7 * time.Second, 20 * time.Second, 60 * time.Second, 5 * time.Minute} {
		time.Sleep(wait)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		log.Printf("memstats: 堆使用 %.1f MB，堆保留 %.1f MB（其中空闲 %.1f / 已归还系统 %.1f），栈 %.1f MB，运行时合计 %.1f MB，GC %d 次，协程 %d 个",
			float64(m.HeapAlloc)/mb, float64(m.HeapSys)/mb, float64(m.HeapIdle)/mb, float64(m.HeapReleased)/mb,
			float64(m.StackSys)/mb, float64(m.Sys)/mb, m.NumGC, runtime.NumGoroutine())
	}
}

// marksLoadNote 返回读入标记文件时遇到的问题，写进启动日志。
func marksLoadNote(s *marks.Store, rep marks.LoadReport) string {
	switch {
	case rep.ReadErr != nil:
		return fmt.Sprintf("，读取失败（只读）: %v", rep.ReadErr)
	case rep.Corrupt != nil && rep.RenamedTo == "":
		return fmt.Sprintf("，文件损坏且改名失败（只读）: %v / %v", rep.Corrupt, rep.RenameErr)
	case rep.Corrupt != nil && rep.Restored < 0:
		return fmt.Sprintf("，文件损坏（%v），已改名为 %s，无可用备份", rep.Corrupt, rep.RenamedTo)
	case rep.Corrupt != nil:
		return fmt.Sprintf("，文件损坏（%v），已改名为 %s，从备份恢复 %d 项", rep.Corrupt, rep.RenamedTo, rep.Restored)
	case s.ReadOnly():
		return fmt.Sprintf("，文件版本 %d 高于本程序（只读）", s.TooNew())
	}
	return ""
}

func fatal(msg string) {
	walk.MsgBox(nil, "Box Browser", msg, walk.MsgBoxIconError)
}
