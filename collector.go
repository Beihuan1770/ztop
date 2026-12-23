package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// Linux 用户态 /proc/<pid>/stat 的时间单位（USER_HZ），x86_64 恒为 100。
	clkTck     = 100.0
	historyLen = 60
)

// CPUSample 是单次采样的 CPU 总体情况。
type CPUSample struct {
	Usage   float64 // 0-100
	PerCore []float64
	Cores   int
	Load1   float64
	Load5   float64
	Load15  float64
}

// MemInfo 是内存与 Swap 使用情况（字节）。
type MemInfo struct {
	Total     uint64
	Available uint64
	Used      uint64
	SwapTotal uint64
	SwapUsed  uint64
}

// UsedPct 返回内存使用百分比。
func (m MemInfo) UsedPct() float64 {
	if m.Total == 0 {
		return 0
	}
	return float64(m.Used) / float64(m.Total) * 100
}

// DiskInfo 是某个挂载分区的磁盘使用情况（字节）。
type DiskInfo struct {
	Mount string
	Total uint64
	Used  uint64
}

// UsedPct 返回磁盘使用百分比。
func (d DiskInfo) UsedPct() float64 {
	if d.Total == 0 {
		return 0
	}
	return float64(d.Used) / float64(d.Total) * 100
}

// NetInfo 是网络速率、累计流量与已建立连接数。
type NetInfo struct {
	RxRate  float64 // 字节/秒
	TxRate  float64 // 字节/秒
	RxTotal uint64
	TxTotal uint64
	Conns   int // 已建立 TCP 连接数
}

// ProcInfo 是单个进程的采样信息。
type ProcInfo struct {
	PID     int
	PPID    int // 父进程 PID
	User    string
	CPU     float64 // 单核为 100，多核可超过 100
	RSS     uint64  // 常驻内存（字节）
	MemPct  float64
	State   string // /proc/<pid>/stat 中的原始状态字母
	StateCN string
	Elapsed time.Duration
	Name    string // 便于辨认的进程名：jar 文件名 / 脚本名 / 可执行文件基名 / comm
	AppPath string // jar / 脚本 / 可执行文件原始路径（详情面板用）
	Ports   []int  // 正在监听的 TCP 端口
	Cmd     string
	Comm    string
}

// ProcDetail 是进程详情面板所需的扩展信息（按需读取）。
type ProcDetail struct {
	PID     int
	PPID    int
	Threads int
	UID     int
	Exe     string
	Cwd     string
	AppPath string
	Ports   []int
	Start   time.Time
}

// Snapshot 是一次完整采集的结果。
type Snapshot struct {
	Host   string
	IP     string
	Time   time.Time
	Uptime time.Duration
	CPU    CPUSample
	Mem    MemInfo
	Disks  []DiskInfo
	Net    NetInfo
	Procs  []ProcInfo
}

// TrendPoint 是趋势图的一个点。
type TrendPoint struct {
	CPU float64
	Mem float64
	Rx  float64
	Tx  float64
}

type cpuTimes struct {
	busy  uint64
	total uint64
}

type procTimes struct {
	utime uint64
	stime uint64
}

// Collector 维护两次采样之间的差值状态，用于计算 CPU%、网络速率等。
type Collector struct {
	host  string
	ip    string
	users map[int]string

	mu         sync.Mutex
	prevTime   time.Time
	prevCPUs   map[string]cpuTimes
	prevCPUAll cpuTimes
	prevNetRx  uint64
	prevNetTx  uint64
	hasNet     bool
	prevProcs  map[int]procTimes
	history    []TrendPoint
}

// NewCollector 创建采集器并读取主机名、IP 与用户映射。
func NewCollector() *Collector {
	host, _ := os.Hostname()
	return &Collector{
		host:      host,
		ip:        localIP(),
		users:     loadUsers(),
		prevCPUs:  map[string]cpuTimes{},
		prevProcs: map[int]procTimes{},
	}
}

// Prime 采集一份基准值（CPU 时间、网络字节、进程时间），让首帧就能算出增量。
func (c *Collector) Prime() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prevCPUs = readCPUStats()
	c.prevCPUAll = c.prevCPUs["cpu"]
	if rx, tx, ok := readNetBytes(); ok {
		c.prevNetRx, c.prevNetTx, c.hasNet = rx, tx, true
	}
	c.prevProcs = readProcTimes()
	c.prevTime = time.Now()
}

// History 返回历史趋势的副本。
func (c *Collector) History() []TrendPoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]TrendPoint, len(c.history))
	copy(out, c.history)
	return out
}

// Collect 执行一次完整采集。
func (c *Collector) Collect() (Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	dt := now.Sub(c.prevTime).Seconds()
	first := c.prevTime.IsZero() || c.prevCPUAll.total == 0
	if dt < 0.05 {
		dt = 0.05
	}

	snap := Snapshot{
		Host:   c.host,
		IP:     c.ip,
		Time:   now,
		Uptime: readUptime(),
	}

	// CPU
	cpus := readCPUStats()
	all := cpus["cpu"]
	cores := len(cpus) - 1
	if cores < 1 {
		cores = 1
	}
	snap.CPU.Cores = cores
	snap.CPU.Load1, snap.CPU.Load5, snap.CPU.Load15 = readLoad()
	snap.CPU.PerCore = make([]float64, 0, cores)
	if first {
		if all.total > 0 {
			snap.CPU.Usage = clampPct(float64(all.busy) / float64(all.total) * 100)
		}
		for i := 0; i < cores; i++ {
			if ct, ok := cpus[fmt.Sprintf("cpu%d", i)]; ok && ct.total > 0 {
				snap.CPU.PerCore = append(snap.CPU.PerCore, clampPct(float64(ct.busy)/float64(ct.total)*100))
			} else {
				snap.CPU.PerCore = append(snap.CPU.PerCore, 0)
			}
		}
	} else {
		snap.CPU.Usage = diffCPU(c.prevCPUAll, all)
		for i := 0; i < cores; i++ {
			key := fmt.Sprintf("cpu%d", i)
			snap.CPU.PerCore = append(snap.CPU.PerCore, diffCPU(c.prevCPUs[key], cpus[key]))
		}
	}
	c.prevCPUs = cpus
	c.prevCPUAll = all

	// 内存与磁盘
	snap.Mem = readMemInfo()
	snap.Disks = readDisks()

	// 网络
	if rx, tx, ok := readNetBytes(); ok {
		snap.Net.RxTotal, snap.Net.TxTotal = rx, tx
		if c.hasNet && !first {
			if rx >= c.prevNetRx {
				snap.Net.RxRate = float64(rx-c.prevNetRx) / dt
			}
			if tx >= c.prevNetTx {
				snap.Net.TxRate = float64(tx-c.prevNetTx) / dt
			}
		}
		c.prevNetRx, c.prevNetTx, c.hasNet = rx, tx, true
	}
	snap.Net.Conns = countEstablished()

	// 进程
	snap.Procs = c.readProcs(dt, snap.Uptime, snap.Mem.Total)
	portMap := readProcPorts()
	for i := range snap.Procs {
		if ports, ok := portMap[snap.Procs[i].PID]; ok {
			snap.Procs[i].Ports = ports
		}
	}

	c.history = append(c.history, TrendPoint{
		CPU: snap.CPU.Usage,
		Mem: snap.Mem.UsedPct(),
		Rx:  snap.Net.RxRate,
		Tx:  snap.Net.TxRate,
	})
	if len(c.history) > historyLen {
		c.history = c.history[len(c.history)-historyLen:]
	}
	c.prevTime = now

	return snap, nil
}

// readProcs 遍历 /proc 读取全部进程，并更新 prevProcs。
func (c *Collector) readProcs(dt float64, uptime time.Duration, memTotal uint64) []ProcInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	procs := make([]ProcInfo, 0, len(entries))
	newPrev := make(map[int]procTimes, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		statData, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		ps, ok := parseProcStatLine(string(statData))
		if !ok {
			continue
		}
		uid, rssKB, ok := readProcStatus(pid)
		if !ok {
			continue
		}

		user := c.users[uid]
		if user == "" {
			user = strconv.Itoa(uid)
		}

		elapsedSec := uptime.Seconds() - float64(ps.startTicks)/clkTck
		if elapsedSec < 0 {
			elapsedSec = 0
		}

		ticks := ps.utime + ps.stime
		var cpuPct float64
		if prev, exists := c.prevProcs[pid]; exists {
			d := int64(ticks) - int64(prev.utime+prev.stime)
			if d > 0 && dt > 0 {
				cpuPct = float64(d) / clkTck / dt * 100
			}
		} else if elapsedSec > 0.5 {
			// 新进程：用生命周期平均 CPU% 兜底
			cpuPct = float64(ticks) / clkTck / elapsedSec * 100
		}
		newPrev[pid] = procTimes{utime: ps.utime, stime: ps.stime}

		args := readCmdlineArgs(pid)
		comm := sanitizeText(ps.comm)
		cmd := sanitizeText(strings.Join(args, " "))
		if cmd == "" {
			cmd = "[" + comm + "]"
		}
		name := sanitizeText(procDisplayName(args, comm))
		appPath := sanitizeText(procAppPath(args))

		rss := rssKB * 1024
		var memPct float64
		if memTotal > 0 {
			memPct = float64(rss) / float64(memTotal) * 100
		}

		procs = append(procs, ProcInfo{
			PID:     pid,
			PPID:    ps.ppid,
			User:    user,
			CPU:     cpuPct,
			RSS:     rss,
			MemPct:  memPct,
			State:   ps.state,
			StateCN: stateCN(ps.state),
			Elapsed: time.Duration(elapsedSec * float64(time.Second)),
			Name:    name,
			AppPath: appPath,
			Cmd:     cmd,
			Comm:    comm,
		})
	}
	c.prevProcs = newPrev
	return procs
}

type procStat struct {
	comm       string
	state      string
	ppid       int
	utime      uint64
	stime      uint64
	startTicks uint64
}

// parseProcStatLine 解析 /proc/<pid>/stat。comm 可能含空格与括号，需从最后一个 ')' 处切分。
func parseProcStatLine(line string) (procStat, bool) {
	var ps procStat
	open := strings.IndexByte(line, '(')
	closeIdx := strings.LastIndexByte(line, ')')
	if open < 0 || closeIdx < 0 || closeIdx <= open {
		return ps, false
	}
	ps.comm = line[open+1 : closeIdx]
	fields := strings.Fields(line[closeIdx+1:])
	if len(fields) < 20 {
		return ps, false
	}
	ps.state = fields[0]
	ps.ppid, _ = strconv.Atoi(fields[1])
	ps.utime, _ = strconv.ParseUint(fields[11], 10, 64)
	ps.stime, _ = strconv.ParseUint(fields[12], 10, 64)
	ps.startTicks, _ = strconv.ParseUint(fields[19], 10, 64)
	return ps, true
}

// readProcTimes 仅读取各进程的 CPU 时间，用作 Prime 基准。
func readProcTimes() map[int]procTimes {
	out := make(map[int]procTimes)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		ps, ok := parseProcStatLine(string(data))
		if !ok {
			continue
		}
		out[pid] = procTimes{utime: ps.utime, stime: ps.stime}
	}
	return out
}

// readProcStatus 从 /proc/<pid>/status 读取真实 UID 与 VmRSS（kB）。
func readProcStatus(pid int) (uid int, rssKB uint64, ok bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		switch {
		case strings.HasPrefix(line, "Uid:"):
			fs := strings.Fields(line)
			if len(fs) >= 2 {
				uid, _ = strconv.Atoi(fs[1])
			}
		case strings.HasPrefix(line, "VmRSS:"):
			fs := strings.Fields(line)
			if len(fs) >= 2 {
				rssKB, _ = strconv.ParseUint(fs[1], 10, 64)
			}
		}
	}
	return uid, rssKB, true
}

// readCmdlineArgs 读取 /proc/<pid>/cmdline，返回参数列表。
func readCmdlineArgs(pid int) []string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || len(data) == 0 {
		return nil
	}
	parts := strings.Split(string(data), "\x00")
	args := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			args = append(args, p)
		}
	}
	return args
}

// procDisplayName 推算便于辨认的进程名：
//   - java：优先取 -jar 后的 jar 文件名，否则取主类名
//   - python / node：取脚本文件名
//   - 其它：取 argv[0] 的基名
//   - 无命令行（内核线程、僵尸）用 comm
func procDisplayName(args []string, comm string) string {
	if len(args) == 0 {
		return comm
	}
	base := filepath.Base(args[0])
	lower := strings.ToLower(base)
	// 通过自定义 glibc 加载器启动的情况：
	// ld-linux-x86-64.so.2 --library-path ... /data/apps/jdk21/bin/java ... drone-x.jar
	if isLoader(lower) {
		for i := 1; i < len(args); i++ {
			if strings.ToLower(filepath.Base(args[i])) == "java" {
				if name := javaMainName(args[i+1:]); name != "" {
					return name
				}
			}
		}
	}
	switch {
	case lower == "java":
		if name := javaMainName(args[1:]); name != "" {
			return name
		}
		return comm
	case strings.HasPrefix(lower, "python") || lower == "node" || lower == "nodejs":
		if name := scriptArgName(args[1:]); name != "" {
			return name
		}
		return comm
	}
	if base == "" || base == "." || base == string(filepath.Separator) {
		return comm
	}
	return base
}

// isLoader 判断可执行文件名是否为动态链接加载器。
func isLoader(name string) bool {
	return strings.HasPrefix(name, "ld-linux") ||
		strings.HasPrefix(name, "ld-musl") ||
		name == "ld.so" ||
		strings.HasPrefix(name, "ld.so.")
}

// javaMainName 从 java 的启动参数里取 jar 文件名（优先）或主类名。
func javaMainName(args []string) string {
	// 真实环境里 -jar 后面可能先跟一串 -D 参数，jar 文件在最后（如
	// `java -D... -jar -Dspring... -Xmx512m drone-gateway.jar`），
	// 所以优先取最后一个以 .jar 结尾的参数。
	jarName := ""
	for _, a := range args {
		if strings.HasSuffix(strings.ToLower(a), ".jar") {
			jarName = a
		}
	}
	if jarName != "" {
		return filepath.Base(jarName)
	}
	// 没有 .jar：跳过选项（含 -cp 的值），第一个非选项参数视为主类。
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-cp", "-classpath", "--class-path":
			i++ // 跳过 classpath 值
		case "-m", "--module":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		default:
			if !strings.HasPrefix(a, "-") {
				return a // 主类名
			}
		}
	}
	return ""
}

// scriptArgName 从 python/node 的参数里取脚本文件名。
func scriptArgName(args []string) string {
	if p := scriptArgPath(args); p != "" {
		return filepath.Base(p)
	}
	return ""
}

// scriptArgPath 从 python/node 的参数里取脚本原始路径。
func scriptArgPath(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-m" {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if a == "-c" || a == "-e" || a == "--eval" {
			return ""
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a
	}
	return ""
}

// lastJarArg 返回最后一个以 .jar 结尾的参数。
func lastJarArg(args []string) string {
	jar := ""
	for _, a := range args {
		if strings.HasSuffix(strings.ToLower(a), ".jar") {
			jar = a
		}
	}
	return jar
}

// procAppPath 返回 jar / 脚本 / 可执行文件的原始路径（详情面板展示用）。
func procAppPath(args []string) string {
	if len(args) == 0 {
		return ""
	}
	base := strings.ToLower(filepath.Base(args[0]))
	if isLoader(base) {
		for i := 1; i < len(args); i++ {
			if strings.ToLower(filepath.Base(args[i])) == "java" {
				return lastJarArg(args[i+1:])
			}
		}
		return ""
	}
	switch {
	case base == "java":
		return lastJarArg(args[1:])
	case strings.HasPrefix(base, "python") || base == "node" || base == "nodejs":
		return scriptArgPath(args[1:])
	}
	if strings.Contains(args[0], "/") {
		return args[0]
	}
	return ""
}

// readProcDetail 按需读取进程详情（exe、cwd、线程数、UID、启动时间等）。
func readProcDetail(p ProcInfo, refTime time.Time) ProcDetail {
	d := ProcDetail{
		PID:     p.PID,
		PPID:    p.PPID,
		AppPath: p.AppPath,
		Ports:   p.Ports,
	}
	if link, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", p.PID)); err == nil {
		d.Exe = sanitizeText(link)
	}
	if link, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", p.PID)); err == nil {
		d.Cwd = sanitizeText(link)
	}
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", p.PID)); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			switch {
			case strings.HasPrefix(line, "Uid:"):
				fs := strings.Fields(line)
				if len(fs) >= 2 {
					d.UID, _ = strconv.Atoi(fs[1])
				}
			case strings.HasPrefix(line, "Threads:"):
				fs := strings.Fields(line)
				if len(fs) >= 2 {
					d.Threads, _ = strconv.Atoi(fs[1])
				}
			}
		}
	}
	if !refTime.IsZero() && p.Elapsed > 0 {
		d.Start = refTime.Add(-p.Elapsed)
	}
	return d
}

// listenInodePorts 读取 /proc/net/tcp{,6} 中处于 LISTEN(0A) 的 socket inode -> 端口。
func listenInodePorts() map[uint64]int {
	out := make(map[uint64]int)
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			fs := strings.Fields(line)
			if len(fs) < 10 || fs[3] != "0A" {
				continue
			}
			idx := strings.LastIndexByte(fs[1], ':')
			if idx < 0 || idx+1 >= len(fs[1]) {
				continue
			}
			port64, err := strconv.ParseUint(fs[1][idx+1:], 16, 16)
			if err != nil {
				continue
			}
			inode, err := strconv.ParseUint(fs[9], 10, 64)
			if err != nil || inode == 0 {
				continue
			}
			out[inode] = int(port64)
		}
	}
	return out
}

// readProcPorts 把 LISTEN 端口映射到进程 PID（扫描 /proc/<pid>/fd 中的 socket inode）。
func readProcPorts() map[int][]int {
	out := make(map[int][]int)
	inodePorts := listenInodePorts()
	if len(inodePorts) == 0 {
		return out
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		fdDir := filepath.Join("/proc", e.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil || len(fds) == 0 {
			continue
		}
		var ports []int
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			inodeStr := strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")
			inode, err := strconv.ParseUint(inodeStr, 10, 64)
			if err != nil {
				continue
			}
			port, ok := inodePorts[inode]
			if !ok {
				continue
			}
			dup := false
			for _, ep := range ports {
				if ep == port {
					dup = true
					break
				}
			}
			if !dup {
				ports = append(ports, port)
			}
		}
		if len(ports) > 0 {
			sort.Ints(ports)
			out[pid] = ports
		}
	}
	return out
}

// readCPUStats 解析 /proc/stat 中的 cpu 行，返回 name -> 累计时间。
func readCPUStats() map[string]cpuTimes {
	res := make(map[string]cpuTimes)
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return res
	}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		res[fields[0]] = parseCPUTimes(fields[1:])
	}
	return res
}

func parseCPUTimes(fields []string) cpuTimes {
	vals := make([]uint64, 0, len(fields))
	for _, f := range fields {
		v, _ := strconv.ParseUint(f, 10, 64)
		vals = append(vals, v)
	}
	var t cpuTimes
	if len(vals) < 4 {
		return t
	}
	idle := vals[3]
	if len(vals) > 4 {
		idle += vals[4] // iowait 也算空闲
	}
	n := len(vals)
	if n > 8 {
		n = 8 // guest 已计入 user，只取前 8 项
	}
	for i := 0; i < n; i++ {
		t.total += vals[i]
	}
	if idle > t.total {
		idle = t.total
	}
	t.busy = t.total - idle
	return t
}

func diffCPU(prev, cur cpuTimes) float64 {
	if cur.total <= prev.total {
		return 0
	}
	total := float64(cur.total - prev.total)
	var busy float64
	if cur.busy > prev.busy {
		busy = float64(cur.busy - prev.busy)
	}
	return clampPct(busy / total * 100)
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func readLoad() (float64, float64, float64) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, 0, 0
	}
	fs := strings.Fields(string(data))
	var vals [3]float64
	for i := 0; i < 3 && i < len(fs); i++ {
		vals[i], _ = strconv.ParseFloat(fs[i], 64)
	}
	return vals[0], vals[1], vals[2]
}

func readUptime() time.Duration {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fs := strings.Fields(string(data))
	if len(fs) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(fs[0], 64)
	if err != nil {
		return 0
	}
	return time.Duration(v * float64(time.Second))
}

func readMemInfo() MemInfo {
	var mi MemInfo
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return mi
	}
	vals := make(map[string]uint64, 64)
	for _, line := range strings.Split(string(data), "\n") {
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			continue
		}
		key := line[:idx]
		fs := strings.Fields(line[idx+1:])
		if len(fs) == 0 {
			continue
		}
		v, err := strconv.ParseUint(fs[0], 10, 64)
		if err != nil {
			continue
		}
		vals[key] = v * 1024
	}
	mi.Total = vals["MemTotal"]
	mi.Available = vals["MemAvailable"]
	if mi.Available == 0 {
		mi.Available = vals["MemFree"] + vals["Buffers"] + vals["Cached"]
	}
	if mi.Available > mi.Total {
		mi.Available = mi.Total
	}
	mi.Used = mi.Total - mi.Available
	mi.SwapTotal = vals["SwapTotal"]
	swapFree := vals["SwapFree"]
	if swapFree > mi.SwapTotal {
		swapFree = mi.SwapTotal
	}
	mi.SwapUsed = mi.SwapTotal - swapFree
	return mi
}

// readDisks 从 /proc/mounts 读取真实块设备分区并统计用量，" / " 排最前。
func readDisks() []DiskInfo {
	mountSet := map[string]bool{}
	if data, err := os.ReadFile("/proc/mounts"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fs := strings.Fields(line)
			if len(fs) < 3 || !isRealFS(fs[2]) {
				continue
			}
			mountSet[unescapeMount(fs[1])] = true
		}
	}
	mounts := make([]string, 0, len(mountSet))
	for m := range mountSet {
		mounts = append(mounts, m)
	}
	sort.Slice(mounts, func(i, j int) bool {
		if mounts[i] == "/" {
			return true
		}
		if mounts[j] == "/" {
			return false
		}
		return mounts[i] < mounts[j]
	})

	disks := make([]DiskInfo, 0, len(mounts))
	var st syscall.Statfs_t
	for _, m := range mounts {
		if err := syscall.Statfs(m, &st); err != nil {
			continue
		}
		bsize := uint64(st.Bsize)
		d := DiskInfo{
			Mount: m,
			Total: st.Blocks * bsize,
			Used:  (st.Blocks - st.Bfree) * bsize,
		}
		if d.Total == 0 {
			continue
		}
		disks = append(disks, d)
	}
	if len(disks) == 0 {
		if err := syscall.Statfs("/", &st); err == nil {
			bsize := uint64(st.Bsize)
			disks = append(disks, DiskInfo{
				Mount: "/",
				Total: st.Blocks * bsize,
				Used:  (st.Blocks - st.Bfree) * bsize,
			})
		}
	}
	return disks
}

func isRealFS(fstype string) bool {
	switch fstype {
	case "ext2", "ext3", "ext4", "xfs", "btrfs", "vfat", "f2fs", "jfs", "zfs", "ntfs", "ntfs3", "reiserfs":
		return true
	}
	return false
}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

// readNetBytes 累加所有非 lo 网卡的收发字节数。
func readNetBytes() (uint64, uint64, bool) {
	data, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0, false
	}
	var rx, tx uint64
	for _, line := range strings.Split(string(data), "\n") {
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			continue
		}
		name := strings.TrimSpace(line[:idx])
		if name == "" || name == "lo" {
			continue
		}
		fs := strings.Fields(line[idx+1:])
		if len(fs) < 16 {
			continue
		}
		r, err1 := strconv.ParseUint(fs[0], 10, 64)
		t, err2 := strconv.ParseUint(fs[8], 10, 64)
		if err1 == nil {
			rx += r
		}
		if err2 == nil {
			tx += t
		}
	}
	return rx, tx, true
}

// countEstablished 统计 /proc/net/tcp 与 tcp6 中 state=01（ESTABLISHED）的连接数。
func countEstablished() int {
	total := 0
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			fs := strings.Fields(line)
			if len(fs) < 4 {
				continue
			}
			if fs[3] == "01" {
				total++
			}
		}
	}
	return total
}

func loadUsers() map[int]string {
	m := make(map[int]string)
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return m
	}
	for _, line := range strings.Split(string(data), "\n") {
		fs := strings.Split(line, ":")
		if len(fs) < 3 {
			continue
		}
		if uid, err := strconv.Atoi(fs[2]); err == nil {
			m[uid] = fs[0]
		}
	}
	return m
}

// sanitizeText 把控制字符替换为空格，避免进程名/命令行中的转义序列破坏终端显示。
func sanitizeText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func stateCN(s string) string {
	switch s {
	case "R":
		return "运行"
	case "S":
		return "睡眠"
	case "D":
		return "不可中断"
	case "Z":
		return "僵尸"
	case "T":
		return "停止"
	case "t":
		return "跟踪停止"
	case "I":
		return "空闲"
	case "X", "x":
		return "退出"
	case "W":
		return "换出"
	case "P":
		return "暂停"
	default:
		return s
	}
}

// localIP 取默认出口 IP，失败则取第一个非回环 IPv4。
func localIP() string {
	if conn, err := net.Dial("udp", "1.1.1.1:80"); err == nil {
		defer conn.Close()
		if a, ok := conn.LocalAddr().(*net.UDPAddr); ok && a.IP != nil {
			return a.IP.String()
		}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if ipnet, ok := a.(*net.IPNet); ok && !ipnet.IP.IsLoopback() && ipnet.IP.To4() != nil {
			return ipnet.IP.String()
		}
	}
	return ""
}
