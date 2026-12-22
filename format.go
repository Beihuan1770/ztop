package main

import (
	"fmt"
	"strings"
	"time"

	runewidth "github.com/mattn/go-runewidth"
)

var sparkChars = []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}

// padCell 把纯文本按显示宽度补齐或截断（中文按 2 列计）。
func padCell(s string, width int, right bool) string {
	if width <= 0 {
		return ""
	}
	s = runewidth.Truncate(s, width, "..")
	pad := width - runewidth.StringWidth(s)
	if pad < 0 {
		pad = 0
	}
	if right {
		return strings.Repeat(" ", pad) + s
	}
	return s + strings.Repeat(" ", pad)
}

func formatBytes(b uint64) string {
	const unit = 1024.0
	if b < uint64(unit) {
		return fmt.Sprintf("%d B", b)
	}
	v := float64(b)
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	i := -1
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

func formatRate(bps float64) string {
	if bps < 1 {
		return "0 B/s"
	}
	if bps < 1024 {
		return fmt.Sprintf("%.0f B/s", bps)
	}
	return formatBytes(uint64(bps)) + "/s"
}

func formatUptime(d time.Duration) string {
	sec := int64(d.Seconds())
	if sec < 0 {
		sec = 0
	}
	days := sec / 86400
	hours := (sec % 86400) / 3600
	mins := (sec % 3600) / 60
	switch {
	case days > 0:
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	case hours > 0:
		return fmt.Sprintf("%d 小时 %d 分", hours, mins)
	case mins > 0:
		return fmt.Sprintf("%d 分钟", mins)
	default:
		return fmt.Sprintf("%d 秒", sec)
	}
}

// formatElapsed 生成进程运行时长（紧凑中文，最多 10~11 列宽）。
func formatElapsed(d time.Duration) string {
	sec := int64(d.Seconds())
	if sec < 0 {
		sec = 0
	}
	switch {
	case sec >= 86400:
		days := sec / 86400
		if days >= 100 {
			return fmt.Sprintf("%d天", days)
		}
		return fmt.Sprintf("%d天%d小时", days, (sec%86400)/3600)
	case sec >= 3600:
		return fmt.Sprintf("%d小时%d分", sec/3600, (sec%3600)/60)
	case sec >= 60:
		return fmt.Sprintf("%d分%d秒", sec/60, sec%60)
	default:
		return fmt.Sprintf("%d秒", sec)
	}
}

func formatInterval(d time.Duration) string {
	if d%time.Second == 0 {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	return fmt.Sprintf("%.1f 秒", d.Seconds())
}

// progressBar 返回纯文本进度条，width 为字符格数。
func progressBar(pct float64, width int) string {
	if width <= 0 {
		return ""
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int(pct/100*float64(width) + 0.5)
	if filled > width {
		filled = width
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

func levelOf(pct float64) int {
	switch {
	case pct >= 90:
		return 2
	case pct >= 75:
		return 1
	default:
		return 0
	}
}

// sparklineMax 以固定上限归一化（用于 0-100 的百分比指标）。
func sparklineMax(vals []float64, max float64) string {
	if len(vals) == 0 {
		return ""
	}
	if max <= 0 {
		return strings.Repeat("▁", len(vals))
	}
	var b strings.Builder
	for _, v := range vals {
		r := v / max
		if r < 0 {
			r = 0
		}
		if r > 1 {
			r = 1
		}
		idx := int(r*7 + 0.5)
		if idx > 7 {
			idx = 7
		}
		b.WriteRune(sparkChars[idx])
	}
	return b.String()
}

func maxVal(vals []float64) float64 {
	m := 0.0
	for _, v := range vals {
		if v > m {
			m = v
		}
	}
	return m
}
