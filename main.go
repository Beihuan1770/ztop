package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

// version 是版本号唯一来源（发布时更新此处）。
var version = "v0.1.7"

func main() {
	versionFlag := flag.Bool("version", false, "显示版本号")
	once := flag.Bool("once", false, "输出一帧纯文本快照后退出（无需交互终端）")
	jsonOut := flag.Bool("json", false, "以 JSON 格式输出一帧快照后退出")
	filterExpr := flag.String("filter", "", "配合 --once / --json 过滤进程：high | zombie | java | 关键字（匹配进程名/命令/用户/PID）")
	interval := flag.Duration("interval", 2*time.Second, "刷新间隔")
	topN := flag.Int("top", 15, "配合 --once 使用，显示的进程数量")

	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "ztop %s · 中文终端进程与资源监控（只读）\n\n", version)
		fmt.Fprintf(out, "用法：\n  ztop [选项]\n\n选项：\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if *versionFlag {
		fmt.Println("ztop " + version)
		return
	}

	if *interval < 500*time.Millisecond {
		*interval = 500 * time.Millisecond
	}

	c := NewCollector()
	c.Prime()

	if *once || *jsonOut {
		// 等一小段，让 /proc/stat 与进程时间产生可计算的差值
		time.Sleep(400 * time.Millisecond)
		snap, err := c.Collect()
		if err != nil {
			fmt.Fprintln(os.Stderr, "采集失败：", err)
			os.Exit(1)
		}
		if e := strings.TrimSpace(*filterExpr); e != "" {
			snap.Procs = filterProcs(snap.Procs, e)
		}
		if *jsonOut {
			printJSON(snap)
		} else {
			printOnce(snap, *topN)
		}
		return
	}

	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
		fmt.Fprintln(os.Stderr, "当前不是交互终端，无法启动界面。可改用：ztop --once")
		os.Exit(1)
	}

	if err := runTUI(c, *interval, version); err != nil {
		fmt.Fprintln(os.Stderr, "启动失败：", err)
		os.Exit(1)
	}
}
