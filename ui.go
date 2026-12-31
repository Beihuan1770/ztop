package main

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	runewidth "github.com/mattn/go-runewidth"
	"golang.org/x/sys/unix"
)

const (
	colPID   = 8
	colUser  = 12
	colCPU   = 7
	colMem   = 9
	colState = 8
	colTime  = 11
	colPort  = 11

	// 前导 1 空格 + 6 列各自后面的分隔空格 + 6 个固定列宽
	fixedColsWidth = 1 + colPID + 1 + colUser + 1 + colCPU + 1 + colMem + 1 + colState + 1 + colTime + 1

	// 终端宽度达到该值时显示「端口」列，否则只在详情面板中显示端口
	portColMinWidth = 110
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
	filterJava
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

	treeMode   bool           // 进程树视图
	treePrefix map[int]string // PID -> 树形前缀

	showDetail bool // 进程详情面板
	detailPID  int
	detail     ProcDetail

	showHelp bool
	err      error

	// 结束进程确认框（大写 K 唤起）
	showKill bool
	killPID  int
	killName string
	killUser string
	killCPU  float64
	killMem  string
	killCmd  string

	// 操作结果提示（底栏显示，下一次按键或约 2 秒后自动消失）
	notice    string
	noticeErr bool
	noticeAt  time.Time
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
	if m.notice != "" && time.Since(m.noticeAt) > 2*time.Second {
		m.notice = ""
	}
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
	if m.showDetail && m.detailPID != 0 {
		if p, ok := m.findProcByPID(m.detailPID); ok {
			m.detail = readProcDetail(p, snap.Time)
		}
	}
}

// findProcByPID 在最新快照中按 PID 查找进程。
func (m *Model) findProcByPID(pid int) (ProcInfo, bool) {
	for i := range m.snap.Procs {
		if m.snap.Procs[i].PID == pid {
			return m.snap.Procs[i], true
		}
	}
	return ProcInfo{}, false
}

// openDetail 打开当前选中进程的详情面板。
func (m *Model) openDetail() {
	if m.selected < 0 || m.selected >= len(m.procs) {
		return
	}
	p := m.procs[m.selected]
	m.detailPID = p.PID
	m.detail = readProcDetail(p, m.snap.Time)
	m.showDetail = true
}

// requestKill 为当前选中的进程弹出结束确认框；受保护的进程直接提示、不弹框。
func (m *Model) requestKill() {
	if m.selected < 0 || m.selected >= len(m.procs) {
		return
	}
	p := m.procs[m.selected]
	switch {
	case p.PID <= 1:
		m.setNotice(fmt.Sprintf("PID %d 是系统初始化进程，禁止结束", p.PID), true)
		return
	case p.PID == os.Getpid():
		m.setNotice("不能结束 ztop 自身", true)
		return
	case p.State == "Z":
		m.setNotice(fmt.Sprintf("PID %d 是僵尸进程，需处理其父进程", p.PID), true)
		return
	case p.Cmd == "["+p.Comm+"]":
		m.setNotice(fmt.Sprintf("PID %d（%s）是内核线程，不能结束", p.PID, p.Name), true)
		return
	}
	m.showKill = true
	m.killPID = p.PID
	m.killName = p.Name
	m.killUser = p.User
	m.killCPU = p.CPU
	m.killMem = fmt.Sprintf("%s (%.1f%%)", formatBytes(p.RSS), p.MemPct)
	m.killCmd = p.Cmd
}

// confirmKill 向确认框锁定的 PID 发送 SIGTERM。
func (m *Model) confirmKill() {
	pid, name := m.killPID, m.killName
	m.showKill = false
	if err := unix.Kill(pid, unix.SIGTERM); err != nil {
		reason := err.Error()
		switch err {
		case unix.EPERM:
			reason = "无权限（仅 root 或进程属主可结束）"
		case unix.ESRCH:
			reason = "进程已退出"
		}
		m.setNotice(fmt.Sprintf("结束进程失败：%s（PID %d %s）", reason, pid, name), true)
		return
	}
	m.setNotice(fmt.Sprintf("已向 PID %d（%s）发送 SIGTERM(15)", pid, name), false)
}

func (m *Model) setNotice(msg string, isErr bool) {
	m.notice = msg
	m.noticeErr = isErr
	m.noticeAt = time.Now()
}

func (m *Model) handleResize(w, h int) {
	m.width = w
	m.height = h
	m.ensureVisible()
}

// handleKey 处理一次按键，返回 true 表示退出程序。
func (m *Model) handleKey(ev keyEvent) bool {
	m.notice = ""
	if m.showHelp {
		if ev.kind == keyCtrlC || (ev.kind == keyRune && ev.r == 'q') {
			return true
		}
		m.showHelp = false
		return false
	}

	if m.showDetail {
		if ev.kind == keyCtrlC {
			return true
		}
		if ev.kind == keyEnter || ev.kind == keyEsc || (ev.kind == keyRune && ev.r == 'q') {
			m.showDetail = false
		}
		return false
	}

	if m.showKill {
		if ev.kind == keyCtrlC {
			return true
		}
		if ev.kind == keyEsc {
			m.showKill = false
			return false
		}
		if ev.kind == keyRune {
			switch ev.r {
			case 'y', 'Y':
				m.confirmKill()
			case 'n', 'N':
				m.showKill = false
			}
		}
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
		case keyEnter:
			m.openDetail()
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
	case 'r':
		if snap, err := m.collector.Collect(); err == nil {
			m.applySnapshot(snap, m.collector.History())
		} else {
			m.err = err
		}
	case 'c':
		m.treeMode = false
		m.sortBy = sortCPU
		m.recompute()
		m.resetSelection()
	case 'm':
		m.treeMode = false
		m.sortBy = sortMem
		m.recompute()
		m.resetSelection()
	case 'i':
		m.treeMode = false
		m.sortBy = sortPID
		m.recompute()
		m.resetSelection()
	case 'f':
		m.treeMode = false
		m.filter = (m.filter + 1) % 4
		m.sortBy = sortCPU // 筛选后默认按 CPU 排序（top）
		m.recompute()
		m.resetSelection()
	case 't':
		m.treeMode = !m.treeMode
		m.recompute()
		m.resetSelection()
	case '/':
		m.treeMode = false
		m.searchMode = true
		m.searchInput = ""
		m.searchTerm = ""
		m.recompute()
		m.resetSelection()
	case 'K':
		m.requestKill()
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
	if m.treeMode {
		m.procs, m.treePrefix = buildProcessTree(m.snap.Procs)
		return
	}
	m.treePrefix = nil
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
		case filterJava:
			if !strings.HasSuffix(strings.ToLower(p.Name), ".jar") {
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
		// 按界面显示精度（1 位小数）比较 CPU，避免 0.0% 之间的隐藏小数导致每 2 秒刷新乱跳；
		// 同值时按内存降序，再按 PID 升序，保证顺序稳定。
		sort.SliceStable(list, func(i, j int) bool {
			ci := math.Round(list[i].CPU*10) / 10
			cj := math.Round(list[j].CPU*10) / 10
			if ci != cj {
				return ci > cj
			}
			if list[i].RSS != list[j].RSS {
				return list[i].RSS > list[j].RSS
			}
			return list[i].PID < list[j].PID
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

// buildProcessTree 按父子关系展开为树形顺序，并返回每个 PID 的树形前缀。
func buildProcessTree(procs []ProcInfo) ([]ProcInfo, map[int]string) {
	byPID := make(map[int]ProcInfo, len(procs))
	for _, p := range procs {
		byPID[p.PID] = p
	}
	children := make(map[int][]ProcInfo)
	var roots []ProcInfo
	for _, p := range procs {
		if p.PPID != 0 && p.PPID != p.PID {
			if _, ok := byPID[p.PPID]; ok {
				children[p.PPID] = append(children[p.PPID], p)
				continue
			}
		}
		roots = append(roots, p)
	}
	sortByPID := func(s []ProcInfo) {
		sort.SliceStable(s, func(i, j int) bool { return s[i].PID < s[j].PID })
	}
	sortByPID(roots)
	for k := range children {
		sortByPID(children[k])
	}

	out := make([]ProcInfo, 0, len(procs))
	prefix := make(map[int]string, len(procs))
	var walk func(p ProcInfo, indent string, isLast, isRoot bool)
	walk = func(p ProcInfo, indent string, isLast, isRoot bool) {
		line := ""
		childIndent := indent
		if !isRoot {
			if isLast {
				line = indent + "└─ "
				childIndent = indent + "   "
			} else {
				line = indent + "├─ "
				childIndent = indent + "│  "
			}
		}
		prefix[p.PID] = line
		out = append(out, p)
		ch := children[p.PID]
		for i, c := range ch {
			walk(c, childIndent, i == len(ch)-1, false)
		}
	}
	for i, r := range roots {
		walk(r, "", i == len(roots)-1, true)
	}
	return out, prefix
}

// portsText 把端口列表转成 "8080,9090" 形式。
func portsText(ports []int) string {
	if len(ports) == 0 {
		return ""
	}
	ss := make([]string, len(ports))
	for i, p := range ports {
		ss[i] = strconv.Itoa(p)
	}
	return strings.Join(ss, ",")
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

// shownDiskCount 是资源区显示的磁盘分区行数（最多 5 个，至少保留 1 行占位）。
func (m Model) shownDiskCount() int {
	n := len(m.snap.Disks)
	if n > 5 {
		n = 5
	}
	if n < 1 {
		n = 1
	}
	return n
}

// resourceLineCount 为资源总览区行数：CPU + 内存 + 磁盘分区 + 网络。
func (m Model) resourceLineCount() int {
	return 3 + m.shownDiskCount()
}

// listRows 为可见进程区行数；固定区域 = 标题/分隔/资源/趋势/分隔/进程标题/表头/底栏 + 末尾留 1 行余量。
func (m Model) listRows() int {
	rows := m.height - 10 - m.resourceLineCount()
	if rows < 3 {
		rows = 3
	}
	return rows
}

const cmdScrollStep = 8

// showPortCol 终端足够宽时在列表显示「端口」列。
func (m Model) showPortCol() bool {
	return m.width >= portColMinWidth
}

// fixedWidth 是除「进程名」「命令」外所有固定列加分隔空格的总宽度。
func (m Model) fixedWidth() int {
	if m.showPortCol() {
		return fixedColsWidth + colPort + 1
	}
	return fixedColsWidth
}

// nameWidth 是「进程名」列宽度：保证命令列至少 18 列，进程名列 8~32 列。
func (m Model) nameWidth() int {
	nw := m.width - m.fixedWidth() - 1 - 18
	if nw > 32 {
		nw = 32
	}
	if nw < 8 {
		nw = 8
	}
	return nw
}

func (m Model) cmdWidth() int {
	cw := m.width - m.fixedWidth() - 1 - m.nameWidth()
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
	if m.showDetail {
		return m.renderDetail()
	}
	if m.showKill {
		return m.renderKillConfirm()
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
	out := make([]string, 0, m.resourceLineCount())

	cpu := m.snap.CPU
	cpuLvl := levelOf(cpu.Usage)
	cpuWarn := ""
	if cpu.Usage >= 90 {
		cpuWarn = "CPU 过高"
	} else if cpu.Usage >= 75 {
		cpuWarn = "CPU 偏高"
	}
	loadLvl := 0
	loadWarn := ""
	if cpu.Cores > 0 {
		ratio := cpu.Load1 / float64(cpu.Cores)
		if ratio >= 2 {
			loadLvl = 2
			loadWarn = "负载过高"
		} else if ratio >= 1 {
			loadLvl = 1
			loadWarn = "负载偏高"
		}
	}
	warnLvl := cpuLvl
	if loadLvl > warnLvl {
		warnLvl = loadLvl
	}
	cpuWarnText := cpuWarn
	if loadWarn != "" {
		if cpuWarnText != "" {
			cpuWarnText += " / " + loadWarn
		} else {
			cpuWarnText = loadWarn
		}
	}
	rest := fmt.Sprintf("%d 核   负载 %.2f %.2f %.2f", cpu.Cores, cpu.Load1, cpu.Load5, cpu.Load15)
	out = append(out, fitLine(m.statRow("CPU", fmt.Sprintf("%.1f%%", cpu.Usage), cpu.Usage, barW, rest, cpuWarnText, warnLvl), w))

	mem := m.snap.Mem
	memPct := mem.UsedPct()
	warn := ""
	if memPct >= 90 {
		warn = "内存紧张"
	} else if memPct >= 75 {
		warn = "内存偏高"
	}
	rest = fmt.Sprintf("%s / %s   Swap %s / %s",
		formatBytes(mem.Used), formatBytes(mem.Total), formatBytes(mem.SwapUsed), formatBytes(mem.SwapTotal))
	out = append(out, fitLine(m.statRow("内存", fmt.Sprintf("%.1f%%", memPct), memPct, barW, rest, warn, levelOf(memPct)), w))

	if len(m.snap.Disks) == 0 {
		out = append(out, fitLine(" "+labelStyle.Render(padCell("磁盘", 5, false))+"  "+dimStyle.Render("--"), w))
	} else {
		disks := m.snap.Disks
		extra := 0
		if len(disks) > 5 {
			extra = len(disks) - 5
			disks = disks[:5]
		}
		for i, disk := range disks {
			diskPct := disk.UsedPct()
			warn = ""
			if diskPct >= 90 {
				warn = "磁盘将满"
			} else if diskPct >= 75 {
				warn = "磁盘偏高"
			}
			mount := disk.Mount
			if mount == "/" {
				mount = "根分区 /"
			}
			rest = fmt.Sprintf("%s / %s   %s", formatBytes(disk.Used), formatBytes(disk.Total), mount)
			if i == len(disks)-1 && extra > 0 {
				rest += fmt.Sprintf("   另有 %d 个分区未显示", extra)
			}
			out = append(out, fitLine(m.statRow("磁盘", fmt.Sprintf("%.1f%%", diskPct), diskPct, barW, rest, warn, levelOf(diskPct)), w))
		}
	}

	net := m.snap.Net
	netLine := " " + labelStyle.Render(padCell("网络", 5, false)) + " " +
		cyanStyle.Render("↓ "+formatRate(net.RxRate)) +
		"   " + greenStyle.Render("↑ "+formatRate(net.TxRate)) +
		"   已建立连接 " + fmt.Sprintf("%d", net.Conns) +
		"   累计收发 " + formatBytes(net.RxTotal) + " / " + formatBytes(net.TxTotal)
	out = append(out, fitLine(netLine, w))
	return out
}

func (m Model) statRow(label, pctText string, pct float64, barW int, rest, warn string, warnLvl int) string {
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
		b.WriteString(levelStyle(warnLvl).Bold(true).Render("[" + warn + "]"))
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
	var left string
	right := dimStyle.Render(fmt.Sprintf("共 %d 个 / 显示 %d 个", len(m.snap.Procs), len(m.procs)))
	if m.treeMode {
		left = labelStyle.Render(" 进程 · 进程树（按 PID）")
		right = dimStyle.Render(fmt.Sprintf("共 %d 个", len(m.procs)))
		return justify(left, right, m.width)
	}
	filterName := "全部"
	switch m.filter {
	case filterHigh:
		filterName = "高占用"
	case filterZombie:
		filterName = "僵尸进程"
	case filterJava:
		filterName = "Java 服务"
	}
	sortName := "CPU"
	switch m.sortBy {
	case sortMem:
		sortName = "内存"
	case sortPID:
		sortName = "PID"
	}
	left = labelStyle.Render(fmt.Sprintf(" 进程 · %s · 按 %s 排序", filterName, sortName))
	if term := strings.TrimSpace(m.searchTerm); term != "" {
		right = yellowStyle.Render("搜索："+term+"  ") + right
	}
	return justify(left, right, m.width)
}

func (m Model) renderTableHeader() string {
	nameW := m.nameWidth()
	cmdW := m.cmdWidth()
	line := " " +
		padCell("PID", colPID, false) + " " +
		padCell("用户", colUser, false) + " " +
		padCell("CPU", colCPU, true) + " " +
		padCell("内存", colMem, true) + " " +
		padCell("状态", colState, false) + " " +
		padCell("运行时长", colTime, false) + " " +
		padCell("进程名", nameW, false) + " "
	if m.showPortCol() {
		line += padCell("端口", colPort, false) + " "
	}
	line += padCell("命令", cmdW, false)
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
		if strings.TrimSpace(m.searchTerm) == "" {
			switch m.filter {
			case filterZombie:
				msg = "  当前没有僵尸进程"
			case filterJava:
				msg = "  当前没有 Java 服务进程"
			}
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
	nameText := p.Name
	if m.treeMode {
		nameText = m.treePrefix[p.PID] + p.Name
	}
	portText := portsText(p.Ports)
	if selected {
		cmdText := p.Cmd
		if m.cmdOffset > 0 {
			cmdText = sliceByWidth(p.Cmd, m.cmdOffset, cmdW)
		}
		plain := " " +
			padCell(strconv.Itoa(p.PID), colPID, false) + " " +
			padCell(p.User, colUser, false) + " " +
			padCell(fmt.Sprintf("%.1f%%", p.CPU), colCPU, true) + " " +
			padCell(formatBytes(p.RSS), colMem, true) + " " +
			padCell(p.StateCN, colState, false) + " " +
			padCell(formatElapsed(p.Elapsed), colTime, false) + " " +
			padCell(nameText, nameW, false) + " "
		if m.showPortCol() {
			plain += padCell(portText, colPort, false) + " "
		}
		plain += padCell(cmdText, cmdW, false)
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
		dimStyle.Render(padCell(strconv.Itoa(p.PID), colPID, false)) + " " +
		cyanStyle.Render(padCell(p.User, colUser, false)) + " " +
		cpuStyle.Render(padCell(fmt.Sprintf("%.1f%%", p.CPU), colCPU, true)) + " " +
		memStyle.Render(padCell(formatBytes(p.RSS), colMem, true)) + " " +
		stateStyle.Render(padCell(p.StateCN, colState, false)) + " " +
		dimStyle.Render(padCell(formatElapsed(p.Elapsed), colTime, false)) + " " +
		normalStyle.Render(padCell(nameText, nameW, false)) + " "
	if m.showPortCol() {
		line += cyanStyle.Render(padCell(portText, colPort, false)) + " "
	}
	line += normalStyle.Render(padCell(p.Cmd, cmdW, false))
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
	if m.notice != "" {
		st := greenStyle
		if m.noticeErr {
			st = redStyle.Bold(true)
		}
		return fitLine(" "+st.Render(m.notice), m.width)
	}
	parts := []string{
		keyStyle.Render("/") + " 搜索",
		keyStyle.Render("c") + " CPU",
		keyStyle.Render("m") + " 内存",
		keyStyle.Render("f") + " 筛选",
		keyStyle.Render("K") + " 结束",
		keyStyle.Render("↑↓") + " 选择",
		keyStyle.Render("←→") + " 命令",
		keyStyle.Render("?") + " 帮助",
		keyStyle.Render("q") + " 退出",
	}
	if m.width >= 90 {
		parts = append(parts,
			keyStyle.Render("i")+" PID",
			keyStyle.Render("r")+" 刷新",
		)
	}
	if m.width >= 110 {
		parts = append(parts,
			keyStyle.Render("Enter")+" 详情",
			keyStyle.Render("t")+" 树",
		)
	}
	return fitLine(" "+strings.Join(parts, "  "), m.width)
}

func dashIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// wrapByWidth 按显示宽度把字符串切成多行（中文按 2 列计算）。
func wrapByWidth(s string, width int) []string {
	if width <= 0 {
		return []string{s}
	}
	if s == "" {
		return []string{""}
	}
	var out []string
	var cur strings.Builder
	col := 0
	for _, r := range s {
		rw := runewidth.RuneWidth(r)
		if col+rw > width && cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
			col = 0
		}
		cur.WriteRune(r)
		col += rw
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func formatStartTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Format("2006-01-02 15:04:05")
}

// renderKillConfirm 渲染结束进程确认面板（Y 确认 / N 取消，Y/N 不区分大小写；面板只显示大写）。
func (m Model) renderKillConfirm() string {
	lines := []string{
		"",
		" " + redStyle.Bold(true).Render("ztop 结束进程确认"),
		" " + dimStyle.Render(strings.Repeat("─", m.width-2)),
	}
	valW := m.width - 16
	if valW < 10 {
		valW = 10
	}
	kv := func(k, v string) string {
		return " " + dimStyle.Render(padCell(k, 8, false)) + " " + padCell(v, valW, false)
	}
	lines = append(lines,
		kv("PID", strconv.Itoa(m.killPID)),
		kv("进程名", m.killName),
		kv("用户", m.killUser),
		kv("CPU", fmt.Sprintf("%.1f%%", m.killCPU)),
		kv("内存", m.killMem),
		kv("信号", "SIGTERM (15)"),
		"",
		" "+dimStyle.Render("SIGTERM(15) 允许进程完成清理后退出，由进程自行决定如何响应。"),
		"",
		" "+headerStyle.Render("命令"),
	)
	cmdMax := m.height - 16
	if cmdMax < 1 {
		cmdMax = 1
	}
	if cmdMax > 4 {
		cmdMax = 4
	}
	for i, l := range wrapByWidth(m.killCmd, m.width-3) {
		if i >= cmdMax {
			break
		}
		lines = append(lines, "   "+l)
	}
	lines = append(lines,
		"",
		" "+keyStyle.Render("Y")+" 确认   "+keyStyle.Render("N")+" 取消",
	)
	maxLines := m.height - 1
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	for i := range lines {
		lines[i] = fitLine(lines[i], m.width)
	}
	return strings.Join(lines, "\n")
}

// renderDetail 渲染进程详情面板（Esc / Enter 返回）。
func (m Model) renderDetail() string {
	d := m.detail
	lines := []string{
		"",
		" " + labelStyle.Bold(true).Render(fmt.Sprintf("ztop 进程详情 · PID %d", d.PID)),
		" " + dimStyle.Render(strings.Repeat("─", m.width-2)),
	}
	p, ok := m.findProcByPID(d.PID)
	if !ok {
		lines = append(lines, "  进程已退出或不存在")
	} else {
		valW := m.width - 16
		if valW < 10 {
			valW = 10
		}
		kv := func(k, v string) string {
			return " " + dimStyle.Render(padCell(k, 12, false)) + " " + padCell(v, valW, false)
		}
		parent := strconv.Itoa(d.PPID)
		if d.PPID > 0 {
			if pp, ok := m.findProcByPID(d.PPID); ok {
				parent = fmt.Sprintf("%d (%s)", d.PPID, pp.Name)
			}
		}
		appPath := d.AppPath
		if appPath != "" && !strings.HasPrefix(appPath, "/") && d.Cwd != "" {
			appPath = strings.TrimRight(d.Cwd, "/") + "/" + appPath
		}
		lines = append(lines,
			kv("进程名", p.Name),
			kv("用户", fmt.Sprintf("%s (UID %d)", p.User, d.UID)),
			kv("状态", fmt.Sprintf("%s · 线程数 %d", p.StateCN, d.Threads)),
			kv("运行时长", fmt.Sprintf("%s · 启动于 %s", formatElapsed(p.Elapsed), formatStartTime(d.Start))),
			kv("CPU", fmt.Sprintf("%.1f%%", p.CPU)),
			kv("内存", fmt.Sprintf("%s (%.1f%%)", formatBytes(p.RSS), p.MemPct)),
			kv("可执行文件", dashIfEmpty(d.Exe)),
			kv("工作目录", dashIfEmpty(d.Cwd)),
			kv("应用路径", dashIfEmpty(appPath)),
			kv("监听端口", dashIfEmpty(portsText(d.Ports))),
			kv("父进程", parent),
			"",
			" "+headerStyle.Render("命令行"),
		)
		for _, l := range wrapByWidth(p.Cmd, m.width-3) {
			lines = append(lines, "   "+l)
		}
	}
	lines = append(lines, "", " "+dimStyle.Render("Esc / Enter 返回"))
	maxLines := m.height - 1
	if len(lines) > maxLines {
		lines = lines[:maxLines-1]
		lines = append(lines, " "+dimStyle.Render("…（内容过长，已截断）"))
	}
	for i := range lines {
		lines[i] = fitLine(lines[i], m.width)
	}
	return strings.Join(lines, "\n")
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
		"   f            切换筛选：全部 → 高占用 → 僵尸进程 → Java 服务（按 CPU 排序）",
		"   ↑ / k        向上选择",
		"   ↓ / j        向下选择",
		"   ← / →        左右滚动查看选中进程的完整命令",
		"   Enter        查看选中进程详情（工作目录 / 端口 / 完整命令等）",
		"   t            切换进程树视图（搜索 / 排序 / 筛选会自动返回列表）",
		"   K            结束选中进程（大写 K 弹确认框，Y 确认 / N 取消，不区分大小写）",
		"   PgUp / PgDn  翻页",
		"   g / G        跳到顶部 / 底部",
		"   Esc          清空搜索",
		"   r            立即刷新",
		"   ?            显示 / 关闭本帮助",
		"   q            退出",
		"",
		" " + headerStyle.Render("说明"),
		"   · 结束进程：选中按大写 K 弹确认框，Y 确认、N/Esc 取消（Y/N 不分大小写），只发送 SIGTERM(15)",
		"   · PID 1、内核线程、僵尸进程和 ztop 自身不可结束",
		"   · 趋势区展示最近一段时间的 CPU / 内存 / 网络（每 " + formatInterval(m.interval) + "一个点，最多 60 点）",
		"   · 颜色含义：绿 = 正常，黄 = 偏高，红 = 异常",
		"   · 高占用筛选条件：CPU ≥ 30% 或 内存占比 ≥ 10%",
		"   · Java 服务筛选条件：进程名以 .jar 结尾",
		"   · 终端宽度 ≥ 110 列时列表显示「端口」列（监听中的 TCP 端口），否则看详情面板",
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
	if len(snap.Disks) == 0 {
		fmt.Printf("磁盘   --\n")
	}
	for _, d := range snap.Disks {
		mount := d.Mount
		if mount == "/" {
			mount = "根分区 /"
		}
		fmt.Printf("磁盘   %6.1f%%  %s / %s   %s\n",
			d.UsedPct(), formatBytes(d.Used), formatBytes(d.Total), mount)
	}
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
		padCell("PID", colPID, false) + " " +
		padCell("用户", colUser, false) + " " +
		padCell("CPU", colCPU, true) + " " +
		padCell("内存", colMem, true) + " " +
		padCell("状态", colState, false) + " " +
		padCell("运行时长", colTime, false) + " " +
		padCell("进程名", 24, false) + " " +
		padCell("端口", colPort, false) + " " +
		"命令")
	for i := 0; i < n; i++ {
		p := procs[i]
		fmt.Println(" " +
			padCell(strconv.Itoa(p.PID), colPID, false) + " " +
			padCell(p.User, colUser, false) + " " +
			padCell(fmt.Sprintf("%.1f%%", p.CPU), colCPU, true) + " " +
			padCell(formatBytes(p.RSS), colMem, true) + " " +
			padCell(p.StateCN, colState, false) + " " +
			padCell(formatElapsed(p.Elapsed), colTime, false) + " " +
			padCell(p.Name, 24, false) + " " +
			padCell(portsText(p.Ports), colPort, false) + " " +
			p.Cmd)
	}
}
