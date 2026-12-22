package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	runewidth "github.com/mattn/go-runewidth"
)

const (
	colPID   = 6
	colUser  = 8
	colCPU   = 7
	colMem   = 9
	colState = 8
	colTime  = 11

	// 前导 1 空格 + 6 列各自后面的分隔空格 + 6 个固定列宽
	fixedColsWidth = 1 + colPID + 1 + colUser + 1 + colCPU + 1 + colMem + 1 + colState + 1 + colTime + 1
)

var (
	titleStyle    = style{fg: "231", bg: "24", bold: true}
	selectedStyle = style{fg: "231", bg: "24"}
	labelStyle    = style{fg: "36", bold: true}
	headerStyle   = style{fg: "36", bold: true}
	dimStyle      = style{fg: "244"}
	cyanStyle     = style{fg: "36"}
	greenStyle    = style{fg: "32"}
	yellowStyle   = style{fg: "33"}
	redStyle      = style{fg: "31"}
	keyStyle      = style{fg: "33", bold: true}
	normalStyle   = style{}
)

func levelStyle(lvl int) style {
	switch lvl {
	case 2:
		return redStyle
	case 1:
		return yellowStyle
	default:
		return greenStyle
	}
}

type sortMode int

const (
	sortCPU sortMode = iota
	sortMem
	sortPID
)

type filterMode int

const (
	filterAll filterMode = iota
	filterHigh
	filterZombie
)

// Model 是界面状态。
type Model struct {
	collector *Collector
	interval  time.Duration
	version   string

	snap    Snapshot
	history []TrendPoint
	procs   []ProcInfo // 过滤+排序后的进程

	width  int
	height int

	sortBy sortMode
	filter filterMode

	selected int
	offset   int

	cmdOffset int // 选中进程命令列的横向滚动偏移（显示列数）
	selPID    int // 当前选中进程的 PID，刷新时用于保持选中

	searchMode  bool
	searchInput string
	searchTerm  string

	showHelp bool
	err      error
}

// NewModel 创建界面模型（默认 100x30，真实终端尺寸由调用方设置）。
func NewModel(c *Collector, interval time.Duration, version string) *Model {
	return &Model{
		collector: c,
		interval:  interval,
		version:   version,
		width:     100,
		height:    30,
	}
}

func (m *Model) applySnapshot(snap Snapshot, history []TrendPoint) {
	m.err = nil
	m.snap = snap
	m.history = history
	prevPID := m.selPID
	m.recompute()
	if prevPID != 0 {
		for i := range m.procs {
			if m.procs[i].PID == prevPID {
				m.selected = i
				break
			}
		}
	}
	m.ensureVisible()
	if len(m.procs) == 0 {
		m.selPID = 0
		m.cmdOffset = 0
	} else {
		if m.procs[m.selected].PID != prevPID {
			m.cmdOffset = 0
		}
		m.selPID = m.procs[m.selected].PID
	}
}

func (m *Model) handleResize(w, h int) {
	m.width = w
	m.height = h
	m.ensureVisible()
}

// handleKey 处理一次按键，返回 true 表示退出程序。
func (m *Model) handleKey(ev keyEvent) bool {
	if m.showHelp {
		if ev.kind == keyCtrlC || (ev.kind == keyRune && ev.r == 'q') {
			return true
		}
		m.showHelp = false
		return false
	}

	if m.searchMode {
		changed := false
		switch ev.kind {
		case keyCtrlC:
			return true
		case keyEnter:
			m.searchMode = false
		case keyEsc:
			m.searchMode = false
			m.searchInput = ""
			m.searchTerm = ""
			changed = true
		case keyBackspace:
			r := []rune(m.searchInput)
			if len(r) > 0 {
				m.searchInput = string(r[:len(r)-1])
				changed = true
			}
		case keyRune:
			m.searchInput += string(ev.r)
			changed = true
		}
		if changed {
			m.searchTerm = m.searchInput
			m.recompute()
			m.resetSelection()
		}
		return false
	}

	if ev.kind == keyCtrlC {
		return true
	}

	if ev.kind != keyRune {
		switch ev.kind {
		case keyUp:
			if m.selected > 0 {
				m.selected--
				m.ensureVisible()
				m.selectionChanged()
			}
		case keyDown:
			if m.selected < len(m.procs)-1 {
				m.selected++
				m.ensureVisible()
				m.selectionChanged()
			}
		case keyLeft:
			if m.cmdOffset > 0 {
				m.cmdOffset -= cmdScrollStep
				if m.cmdOffset < 0 {
					m.cmdOffset = 0
				}
			}
		case keyRight:
			if m.selected >= 0 && m.selected < len(m.procs) {
				total := runewidth.StringWidth(m.procs[m.selected].Cmd)
				maxOff := total - m.cmdWidth()
				if maxOff > 0 && m.cmdOffset < maxOff {
					m.cmdOffset += cmdScrollStep
					if m.cmdOffset > maxOff {
						m.cmdOffset = maxOff
					}
				}
			}
		case keyPgUp:
			m.selected -= m.listRows()
			if m.selected < 0 {
				m.selected = 0
			}
			m.ensureVisible()
			m.selectionChanged()
		case keyPgDown:
			m.selected += m.listRows()
			if n := len(m.procs) - 1; m.selected > n {
				m.selected = n
			}
			if m.selected < 0 {
				m.selected = 0
			}
			m.ensureVisible()
			m.selectionChanged()
		case keyHome:
			m.selected = 0
			m.ensureVisible()
			m.selectionChanged()
		case keyEnd:
			if n := len(m.procs); n > 0 {
				m.selected = n - 1
			}
			m.ensureVisible()
			m.selectionChanged()
		case keyEsc:
			if m.searchTerm != "" {
				m.searchInput = ""
				m.searchTerm = ""
				m.recompute()
				m.resetSelection()
			}
		}
		return false
	}

	switch ev.r {
	case 'q':
		return true
	case '?':
		m.showHelp = true
	case 'c':
		m.sortBy = sortCPU
		m.recompute()
		m.resetSelection()
	case 'm':
		m.sortBy = sortMem
		m.recompute()
		m.resetSelection()
	case 'i':
		m.sortBy = sortPID
		m.recompute()
		m.resetSelection()
	case 'f':
		m.filter = (m.filter + 1) % 3
		m.recompute()
		m.resetSelection()
	case '/':
		m.searchMode = true
		m.searchInput = ""
		m.searchTerm = ""
		m.recompute()
		m.resetSelection()
	case 'k':
		if m.selected > 0 {
			m.selected--
			m.ensureVisible()
			m.selectionChanged()
		}
	case 'j':
		if m.selected < len(m.procs)-1 {
			m.selected++
			m.ensureVisible()
			m.selectionChanged()
		}
	case 'g':
		m.selected = 0
		m.ensureVisible()
		m.selectionChanged()
	case 'G':
		if n := len(m.procs); n > 0 {
			m.selected = n - 1
		}
		m.ensureVisible()
		m.selectionChanged()
	}
	return false
}

// recompute 按当前搜索词、筛选条件和排序方式生成列表。
func (m *Model) recompute() {
	term := strings.ToLower(strings.TrimSpace(m.searchTerm))
	list := make([]ProcInfo, 0, len(m.snap.Procs))
	for _, p := range m.snap.Procs {
		switch m.filter {
		case filterHigh:
			if !(p.CPU >= 30 || p.MemPct >= 10) {
				continue
			}
		case filterZombie:
			if p.State != "Z" {
				continue
			}
		}
		if term != "" {
			if !strings.Contains(strings.ToLower(p.Cmd), term) &&
				!strings.Contains(strings.ToLower(p.Comm), term) &&
				!strings.Contains(strings.ToLower(p.User), term) &&
				!strings.Contains(strconv.Itoa(p.PID), term) {
				continue
			}
		}
		list = append(list, p)
	}
	switch m.sortBy {
	case sortCPU:
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].CPU != list[j].CPU {
				return list[i].CPU > list[j].CPU
			}
			return list[i].RSS > list[j].RSS
		})
	case sortMem:
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].RSS != list[j].RSS {
				return list[i].RSS > list[j].RSS
			}
			return list[i].CPU > list[j].CPU
		})
	case sortPID:
		sort.SliceStable(list, func(i, j int) bool { return list[i].PID < list[j].PID })
	}
	m.procs = list
}

func (m *Model) resetSelection() {
	m.selected = 0
	m.offset = 0
	m.ensureVisible()
	m.selectionChanged()
}

// selectionChanged 在选中行变化后重置命令列横向滚动，并记录选中 PID。
func (m *Model) selectionChanged() {
	m.cmdOffset = 0
	if m.selected >= 0 && m.selected < len(m.procs) {
		m.selPID = m.procs[m.selected].PID
	} else {
		m.selPID = 0
	}
}

func (m *Model) ensureVisible() {
	rows := m.listRows()
	n := len(m.procs)
	if n == 0 {
		m.selected = 0
		m.offset = 0
		return
	}
	if m.selected < 0 {
		m.selected = 0
	}
	if m.selected >= n {
		m.selected = n - 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
	if m.selected < m.offset {
		m.offset = m.selected
	}
	if m.selected >= m.offset+rows {
		m.offset = m.selected - rows + 1
	}
	if maxOff := n - rows; maxOff > 0 && m.offset > maxOff {
		m.offset = maxOff
	}
}

// listRows 为可见进程区行数；其余固定区域共 13 行，底部留 1 行余量。
func (m Model) listRows() int {
	rows := m.height - 14
	if rows < 3 {
		rows = 3
	}
	return rows
}

const cmdScrollStep = 8

// nameWidth 是「进程名」列宽度：保证命令列至少 18 列，进程名列 8~32 列。
func (m Model) nameWidth() int {
	nw := m.width - fixedColsWidth - 1 - 18
	if nw > 32 {
		nw = 32
	}
	if nw < 8 {
		nw = 8
	}
	return nw
}

func (m Model) cmdWidth() int {
	cw := m.width - fixedColsWidth - 1 - m.nameWidth()
	if cw < 6 {
		cw = 6
	}
	return cw
}

// sliceByWidth 从 s 中按显示列截取 [start, start+width) 的内容（中文按 2 列计算）。
func sliceByWidth(s string, start, width int) string {
	if start < 0 {
		start = 0
	}
	if width <= 0 {
		return ""
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		rw := runewidth.RuneWidth(r)
		if col+rw <= start {
			col += rw
			continue
		}
		if col < start {
			// 宽字符跨过起始边界，跳过
			col += rw
			continue
		}
		if col-start+rw > width {
			break
		}
		b.WriteRune(r)
		col += rw
	}
	return b.String()
}

// fitLine 按终端显示宽度裁剪并补满空格。
func fitLine(s string, width int) string {
	if width <= 0 {
		return ""
	}
	s = ansi.Truncate(s, width, "")
	if w := ansi.StringWidth(s); w < width {
		s += strings.Repeat(" ", width-w)
	}
	return s
}

func divider(w int) string {
	if w <= 0 {
		return ""
	}
	return dimStyle.Render(strings.Repeat("─", w))
}

func justify(left, right string, width int) string {
	gap := width - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		gap = 1
	}
	return fitLine(left+strings.Repeat(" ", gap)+right, width)
}

// View 生成整屏文本（每行宽度不超过 m.width）。
func (m Model) View() string {
	if m.width < 70 || m.height < 18 {
		return fmt.Sprintf("ztop %s\n终端窗口太小，请放大到至少 70×18（当前 %d×%d）", m.version, m.width, m.height)
	}
	if m.showHelp {
		return m.renderHelp()
	}
	lines := make([]string, 0, m.height)
	lines = append(lines, m.renderTitle())
	lines = append(lines, divider(m.width))
	lines = append(lines, m.renderResources()...)
	lines = append(lines, m.renderTrends()...)
	lines = append(lines, divider(m.width))
	lines = append(lines, m.renderProcHeader())
	lines = append(lines, m.renderTableHeader())
	lines = append(lines, m.renderProcRows()...)
	lines = append(lines, m.renderFooter())
	return strings.Join(lines, "\n")
}

func (m Model) renderTitle() string {
	left := fmt.Sprintf(" ztop %s  ·  %s", m.version, m.snap.Host)
	if m.snap.Host == "" {
		left = fmt.Sprintf(" ztop %s", m.version)
	}
	if m.snap.IP != "" {
		left += " (" + m.snap.IP + ")"
	}
	clock := "--:--:--"
	uptime := "—"
	if !m.snap.Time.IsZero() {
		clock = m.snap.Time.Format("15:04:05")
		uptime = formatUptime(m.snap.Uptime)
	}
	right := fmt.Sprintf("%s · 已运行 %s · 每 %s刷新 ", clock, uptime, formatInterval(m.interval))
	return titleStyle.Render(justify(left, right, m.width))
}

func (m Model) renderResources() []string {
	w := m.width
	barW := 20
	if w < 96 {
		barW = 14
	}
	if w < 82 {
		barW = 10
	}
	out := make([]string, 0, 4)

	cpu := m.snap.CPU
	warn := ""
	if cpu.Usage >= 90 {
		warn = "CPU 过高"
	} else if cpu.Usage >= 75 {
		warn = "CPU 偏高"
	}
	rest := fmt.Sprintf("%d 核   负载 %.2f %.2f %.2f", cpu.Cores, cpu.Load1, cpu.Load5, cpu.Load15)
	out = append(out, fitLine(m.statRow("CPU", fmt.Sprintf("%.1f%%", cpu.Usage), cpu.Usage, barW, rest, warn), w))

	mem := m.snap.Mem
	memPct := mem.UsedPct()
	warn = ""
	if memPct >= 90 {
		warn = "内存紧张"
	} else if memPct >= 75 {
		warn = "内存偏高"
	}
	rest = fmt.Sprintf("%s / %s   Swap %s / %s",
		formatBytes(mem.Used), formatBytes(mem.Total), formatBytes(mem.SwapUsed), formatBytes(mem.SwapTotal))
	out = append(out, fitLine(m.statRow("内存", fmt.Sprintf("%.1f%%", memPct), memPct, barW, rest, warn), w))

	disk := m.snap.Disk
	diskPct := disk.UsedPct()
	warn = ""
	if diskPct >= 90 {
		warn = "磁盘将满"
	} else if diskPct >= 75 {
		warn = "磁盘偏高"
	}
	rest = fmt.Sprintf("%s / %s   根分区 /", formatBytes(disk.Used), formatBytes(disk.Total))
	out = append(out, fitLine(m.statRow("磁盘", fmt.Sprintf("%.1f%%", diskPct), diskPct, barW, rest, warn), w))

	net := m.snap.Net
	netLine := " " + labelStyle.Render(padCell("网络", 5, false)) + " " +
		cyanStyle.Render("↓ "+formatRate(net.RxRate)) +
		"   " + greenStyle.Render("↑ "+formatRate(net.TxRate)) +
		"   已建立连接 " + fmt.Sprintf("%d", net.Conns) +
		"   累计收发 " + formatBytes(net.RxTotal) + " / " + formatBytes(net.TxTotal)
	out = append(out, fitLine(netLine, w))
	return out
}

func (m Model) statRow(label, pctText string, pct float64, barW int, rest, warn string) string {
	lvl := levelOf(pct)
	var b strings.Builder
	b.WriteString(" ")
	b.WriteString(labelStyle.Render(padCell(label, 5, false)))
	b.WriteString(" ")
	b.WriteString(levelStyle(lvl).Render(padCell(pctText, 7, true)))
	b.WriteString("  ")
	b.WriteString(levelStyle(lvl).Render(progressBar(pct, barW)))
	b.WriteString("  ")
	b.WriteString(rest)
	if warn != "" {
		b.WriteString("  ")
		b.WriteString(levelStyle(lvl).Bold(true).Render("[" + warn + "]"))
	}
	return b.String()
}

func (m Model) renderTrends() []string {
	w := m.width
	const labelW = 6
	out := make([]string, 0, 3)

	labels := []string{" CPU", " 内存", " 网络"}

	extract := func(fn func(TrendPoint) float64) []float64 {
		vals := make([]float64, len(m.history))
		for i, p := range m.history {
			vals[i] = fn(p)
		}
		return vals
	}
	lastN := func(vals []float64, n int) []float64 {
		if n <= 0 || len(vals) <= n {
			return vals
		}
		return vals[len(vals)-n:]
	}

	if len(m.history) == 0 {
		ph := dimStyle.Render(" 等待采样…")
		for _, lb := range labels {
			out = append(out, fitLine(labelStyle.Render(padCell(lb, labelW, false))+ph, w))
		}
		return out
	}

	avail := w - labelW - 2 - 7 - 8
	if avail > 60 {
		avail = 60
	}
	if avail < 10 {
		avail = 10
	}
	cpuVals := lastN(extract(func(p TrendPoint) float64 { return p.CPU }), avail)
	memVals := lastN(extract(func(p TrendPoint) float64 { return p.Mem }), avail)

	cpuLine := labelStyle.Render(padCell(labels[0], labelW, false)) +
		cyanStyle.Render(sparklineMax(cpuVals, 100)) +
		"   " + levelStyle(levelOf(m.snap.CPU.Usage)).Render(fmt.Sprintf("%.1f%%", m.snap.CPU.Usage))
	memLine := labelStyle.Render(padCell(labels[1], labelW, false)) +
		cyanStyle.Render(sparklineMax(memVals, 100)) +
		"   " + levelStyle(levelOf(m.snap.Mem.UsedPct())).Render(fmt.Sprintf("%.1f%%", m.snap.Mem.UsedPct()))

	half := (w - labelW - 3 - 10 - 3 - 10 - 2) / 2
	if half > 30 {
		half = 30
	}
	if half < 8 {
		half = 8
	}
	rxVals := lastN(extract(func(p TrendPoint) float64 { return p.Rx }), half)
	txVals := lastN(extract(func(p TrendPoint) float64 { return p.Tx }), half)
	netLine := labelStyle.Render(padCell(labels[2], labelW, false)) +
		cyanStyle.Render("↓ "+sparklineMax(rxVals, maxVal(rxVals))) + " " +
		cyanStyle.Render(formatRate(m.snap.Net.RxRate)) +
		"  " + greenStyle.Render("↑ "+sparklineMax(txVals, maxVal(txVals))) + " " +
		greenStyle.Render(formatRate(m.snap.Net.TxRate))

	out = append(out, fitLine(cpuLine, w), fitLine(memLine, w), fitLine(netLine, w))
	return out
}

func (m Model) renderProcHeader() string {
	filterName := "全部"
	switch m.filter {
	case filterHigh:
		filterName = "高占用"
	case filterZombie:
		filterName = "僵尸进程"
	}
	sortName := "CPU"
	switch m.sortBy {
	case sortMem:
		sortName = "内存"
	case sortPID:
		sortName = "PID"
	}
	left := labelStyle.Render(fmt.Sprintf(" 进程 · %s · 按 %s 排序", filterName, sortName))
	right := dimStyle.Render(fmt.Sprintf("共 %d 个 / 显示 %d 个", len(m.snap.Procs), len(m.procs)))
	if term := strings.TrimSpace(m.searchTerm); term != "" {
		right = yellowStyle.Render("搜索："+term+"  ") + right
	}
	return justify(left, right, m.width)
}

func (m Model) renderTableHeader() string {
	nameW := m.nameWidth()
	cmdW := m.cmdWidth()
	line := " " +
		padCell("PID", colPID, true) + " " +
		padCell("用户", colUser, false) + " " +
		padCell("CPU", colCPU, true) + " " +
		padCell("内存", colMem, true) + " " +
		padCell("状态", colState, false) + " " +
		padCell("运行时长", colTime, false) + " " +
		padCell("进程名", nameW, false) + " " +
		padCell("命令", cmdW, false)
	return headerStyle.Render(fitLine(line, m.width))
}

func (m Model) renderProcRows() []string {
	rows := m.listRows()
	out := make([]string, 0, rows)

	if len(m.snap.Procs) == 0 && m.snap.Time.IsZero() {
		out = append(out, dimStyle.Render("  正在采集…"))
		for len(out) < rows {
			out = append(out, "")
		}
		return out
	}
	if len(m.procs) == 0 {
		msg := "  没有匹配的进程"
		if m.filter == filterZombie && strings.TrimSpace(m.searchTerm) == "" {
			msg = "  当前没有僵尸进程"
		}
		out = append(out, dimStyle.Render(msg))
		for len(out) < rows {
			out = append(out, "")
		}
		return out
	}

	start := m.offset
	end := start + rows
	if end > len(m.procs) {
		end = len(m.procs)
	}
	nameW := m.nameWidth()
	cmdW := m.cmdWidth()
	for i := start; i < end; i++ {
		out = append(out, m.procRow(m.procs[i], i == m.selected, nameW, cmdW))
	}
	for len(out) < rows {
		out = append(out, "")
	}
	return out
}

func (m Model) procRow(p ProcInfo, selected bool, nameW, cmdW int) string {
	if selected {
		cmdText := p.Cmd
		if m.cmdOffset > 0 {
			cmdText = sliceByWidth(p.Cmd, m.cmdOffset, cmdW)
		}
		plain := " " +
			padCell(strconv.Itoa(p.PID), colPID, true) + " " +
			padCell(p.User, colUser, false) + " " +
			padCell(fmt.Sprintf("%.1f%%", p.CPU), colCPU, true) + " " +
			padCell(formatBytes(p.RSS), colMem, true) + " " +
			padCell(p.StateCN, colState, false) + " " +
			padCell(formatElapsed(p.Elapsed), colTime, false) + " " +
			padCell(p.Name, nameW, false) + " " +
			padCell(cmdText, cmdW, false)
		return selectedStyle.Render(fitLine(plain, m.width))
	}

	cpuStyle := normalStyle
	if p.CPU >= 80 {
		cpuStyle = redStyle.Bold(true)
	} else if p.CPU >= 50 {
		cpuStyle = yellowStyle
	}
	memStyle := normalStyle
	if p.MemPct >= 25 {
		memStyle = redStyle.Bold(true)
	} else if p.MemPct >= 10 {
		memStyle = yellowStyle
	}
	stateStyle := normalStyle
	if p.State == "Z" {
		stateStyle = redStyle.Bold(true)
	}

	line := " " +
		dimStyle.Render(padCell(strconv.Itoa(p.PID), colPID, true)) + " " +
		cyanStyle.Render(padCell(p.User, colUser, false)) + " " +
		cpuStyle.Render(padCell(fmt.Sprintf("%.1f%%", p.CPU), colCPU, true)) + " " +
		memStyle.Render(padCell(formatBytes(p.RSS), colMem, true)) + " " +
		stateStyle.Render(padCell(p.StateCN, colState, false)) + " " +
		dimStyle.Render(padCell(formatElapsed(p.Elapsed), colTime, false)) + " " +
		normalStyle.Render(padCell(p.Name, nameW, false)) + " " +
		normalStyle.Render(padCell(p.Cmd, cmdW, false))
	return fitLine(line, m.width)
}

func (m Model) renderFooter() string {
	if m.searchMode {
		left := " " + yellowStyle.Bold(true).Render("搜索：") + m.searchInput + yellowStyle.Render("_")
		right := dimStyle.Render("Enter 确认 · Esc 取消 ") + ""
		return justify(left, right, m.width)
	}
	if m.err != nil {
		return fitLine(" "+redStyle.Render("采集出错："+m.err.Error()), m.width)
	}
	parts := []string{
		keyStyle.Render("/") + " 搜索",
		keyStyle.Render("c") + " CPU",
		keyStyle.Render("m") + " 内存",
		keyStyle.Render("i") + " PID",
		keyStyle.Render("f") + " 筛选",
		keyStyle.Render("↑↓") + " 选择",
		keyStyle.Render("←→") + " 命令",
		keyStyle.Render("r") + " 刷新",
		keyStyle.Render("?") + " 帮助",
		keyStyle.Render("q") + " 退出",
	}
	return fitLine(" "+strings.Join(parts, "  "), m.width)
}

func (m Model) renderHelp() string {
	lines := []string{
		"",
		" " + labelStyle.Bold(true).Render("ztop 中文终端监控 · 帮助"),
		"",
		" " + headerStyle.Render("快捷键"),
		"   /            搜索进程（命令 / 用户 / PID，输入即过滤）",
		"   c            按 CPU 占用排序",
		"   m            按内存占用排序",
		"   i            按 PID 排序",
		"   f            切换筛选：全部 → 高占用 → 僵尸进程",
		"   ↑ / k        向上选择",
		"   ↓ / j        向下选择",
		"   ← / →        左右滚动查看选中进程的完整命令",
		"   PgUp / PgDn  翻页",
		"   g / G        跳到顶部 / 底部",
		"   Esc          清空搜索",
		"   r            立即刷新",
		"   ?            显示 / 关闭本帮助",
		"   q            退出",
		"",
		" " + headerStyle.Render("说明"),
		"   · 只读模式：只查看，不会结束或修改任何进程",
		"   · 趋势区展示最近一段时间的 CPU / 内存 / 网络（每 " + formatInterval(m.interval) + "一个点，最多 60 点）",
		"   · 颜色含义：绿 = 正常，黄 = 偏高，红 = 异常",
		"   · 高占用筛选条件：CPU ≥ 30% 或 内存占比 ≥ 10%",
		"",
		" " + dimStyle.Render("按任意键返回"),
	}
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, fitLine(l, m.width))
	}
	return strings.Join(out, "\n")
}

// printOnce 输出一帧纯文本快照（供 --once 模式与自动化验证使用）。
func printOnce(snap Snapshot, topN int) {
	host := snap.Host
	if host == "" {
		host = "unknown"
	}
	if snap.IP != "" {
		host += " (" + snap.IP + ")"
	}
	fmt.Printf("%s · %s · 已运行 %s\n", host, snap.Time.Format("2006-01-02 15:04:05"), formatUptime(snap.Uptime))
	fmt.Println(strings.Repeat("─", 78))
	fmt.Printf("CPU    %6.1f%%  %d 核   负载 %.2f %.2f %.2f\n",
		snap.CPU.Usage, snap.CPU.Cores, snap.CPU.Load1, snap.CPU.Load5, snap.CPU.Load15)
	fmt.Printf("内存   %6.1f%%  %s / %s   Swap %s / %s\n",
		snap.Mem.UsedPct(), formatBytes(snap.Mem.Used), formatBytes(snap.Mem.Total),
		formatBytes(snap.Mem.SwapUsed), formatBytes(snap.Mem.SwapTotal))
	fmt.Printf("磁盘   %6.1f%%  %s / %s   根分区 /\n",
		snap.Disk.UsedPct(), formatBytes(snap.Disk.Used), formatBytes(snap.Disk.Total))
	fmt.Printf("网络   ↓ %s  ↑ %s   已建立连接 %d   累计收发 %s / %s\n",
		formatRate(snap.Net.RxRate), formatRate(snap.Net.TxRate), snap.Net.Conns,
		formatBytes(snap.Net.RxTotal), formatBytes(snap.Net.TxTotal))
	fmt.Println(strings.Repeat("─", 78))

	procs := make([]ProcInfo, len(snap.Procs))
	copy(procs, snap.Procs)
	sort.SliceStable(procs, func(i, j int) bool { return procs[i].CPU > procs[j].CPU })

	n := topN
	if n <= 0 || n > len(procs) {
		n = len(procs)
	}
	fmt.Printf("进程（按 CPU 排序，显示前 %d 个，共 %d 个）\n", n, len(procs))
	fmt.Println(" " +
		padCell("PID", colPID, true) + " " +
		padCell("用户", colUser, false) + " " +
		padCell("CPU", colCPU, true) + " " +
		padCell("内存", colMem, true) + " " +
		padCell("状态", colState, false) + " " +
		padCell("运行时长", colTime, false) + " " +
		padCell("进程名", 24, false) + " " +
		"命令")
	for i := 0; i < n; i++ {
		p := procs[i]
		fmt.Println(" " +
			padCell(strconv.Itoa(p.PID), colPID, true) + " " +
			padCell(p.User, colUser, false) + " " +
			padCell(fmt.Sprintf("%.1f%%", p.CPU), colCPU, true) + " " +
			padCell(formatBytes(p.RSS), colMem, true) + " " +
			padCell(p.StateCN, colState, false) + " " +
			padCell(formatElapsed(p.Elapsed), colTime, false) + " " +
			padCell(p.Name, 24, false) + " " +
			p.Cmd)
	}
}
