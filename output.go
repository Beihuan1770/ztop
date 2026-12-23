package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

// filterProcs 供 --once / --json 命令行过滤使用：
//   - high：CPU ≥ 30% 或 内存占比 ≥ 10%
//   - zombie：僵尸进程
//   - java：进程名以 .jar 结尾（Java 服务）
//   - 其他：按关键字匹配进程名 / 命令 / 用户 / PID
func filterProcs(procs []ProcInfo, expr string) []ProcInfo {
	e := strings.ToLower(strings.TrimSpace(expr))
	if e == "" || e == "all" {
		return procs
	}
	out := make([]ProcInfo, 0, len(procs))
	for _, p := range procs {
		if e == "high" {
			if !(p.CPU >= 30 || p.MemPct >= 10) {
				continue
			}
		} else if e == "zombie" {
			if p.State != "Z" {
				continue
			}
		} else if e == "java" {
			if !strings.HasSuffix(strings.ToLower(p.Name), ".jar") {
				continue
			}
		} else if !strings.Contains(strings.ToLower(p.Name), e) &&
			!strings.Contains(strings.ToLower(p.Cmd), e) &&
			!strings.Contains(strings.ToLower(p.User), e) &&
			!strings.Contains(strconv.Itoa(p.PID), e) {
			continue
		}
		out = append(out, p)
	}
	return out
}

type jsonCPU struct {
	UsagePercent float64 `json:"usage_percent"`
	Cores        int     `json:"cores"`
	Load1        float64 `json:"load1"`
	Load5        float64 `json:"load5"`
	Load15       float64 `json:"load15"`
}

type jsonMemory struct {
	TotalBytes     uint64  `json:"total_bytes"`
	UsedBytes      uint64  `json:"used_bytes"`
	UsedPercent    float64 `json:"used_percent"`
	SwapTotalBytes uint64  `json:"swap_total_bytes"`
	SwapUsedBytes  uint64  `json:"swap_used_bytes"`
}

type jsonDisk struct {
	Mount       string  `json:"mount"`
	TotalBytes  uint64  `json:"total_bytes"`
	UsedBytes   uint64  `json:"used_bytes"`
	UsedPercent float64 `json:"used_percent"`
}

type jsonNetwork struct {
	RxRateBytesPerSec float64 `json:"rx_rate_bytes_per_sec"`
	TxRateBytesPerSec float64 `json:"tx_rate_bytes_per_sec"`
	RxTotalBytes      uint64  `json:"rx_total_bytes"`
	TxTotalBytes      uint64  `json:"tx_total_bytes"`
	EstablishedConns  int     `json:"established_connections"`
}

type jsonProc struct {
	PID            int     `json:"pid"`
	PPID           int     `json:"ppid"`
	User           string  `json:"user"`
	Name           string  `json:"name"`
	AppPath        string  `json:"app_path"`
	Cmd            string  `json:"command"`
	CPUPercent     float64 `json:"cpu_percent"`
	RSSBytes       uint64  `json:"rss_bytes"`
	MemPercent     float64 `json:"mem_percent"`
	State          string  `json:"state"`
	StateCN        string  `json:"state_cn"`
	ElapsedSeconds float64 `json:"elapsed_seconds"`
	Ports          []int   `json:"ports"`
}

type jsonSnapshotDoc struct {
	Host          string      `json:"host"`
	IP            string      `json:"ip"`
	Time          string      `json:"time"`
	UptimeSeconds int64       `json:"uptime_seconds"`
	CPU           jsonCPU     `json:"cpu"`
	Memory        jsonMemory  `json:"memory"`
	Disks         []jsonDisk  `json:"disks"`
	Network       jsonNetwork `json:"network"`
	Processes     []jsonProc  `json:"processes"`
}

// printJSON 输出 JSON 格式快照（供脚本 / 巡检使用）。
func printJSON(snap Snapshot) {
	doc := jsonSnapshotDoc{
		Host:          snap.Host,
		IP:            snap.IP,
		Time:          snap.Time.Format(time.RFC3339),
		UptimeSeconds: int64(snap.Uptime.Seconds()),
		CPU: jsonCPU{
			UsagePercent: round2(snap.CPU.Usage),
			Cores:        snap.CPU.Cores,
			Load1:        snap.CPU.Load1,
			Load5:        snap.CPU.Load5,
			Load15:       snap.CPU.Load15,
		},
		Memory: jsonMemory{
			TotalBytes:     snap.Mem.Total,
			UsedBytes:      snap.Mem.Used,
			UsedPercent:    round2(snap.Mem.UsedPct()),
			SwapTotalBytes: snap.Mem.SwapTotal,
			SwapUsedBytes:  snap.Mem.SwapUsed,
		},
		Network: jsonNetwork{
			RxRateBytesPerSec: round2(snap.Net.RxRate),
			TxRateBytesPerSec: round2(snap.Net.TxRate),
			RxTotalBytes:      snap.Net.RxTotal,
			TxTotalBytes:      snap.Net.TxTotal,
			EstablishedConns:  snap.Net.Conns,
		},
		Disks:     make([]jsonDisk, 0, len(snap.Disks)),
		Processes: make([]jsonProc, 0, len(snap.Procs)),
	}
	for _, d := range snap.Disks {
		doc.Disks = append(doc.Disks, jsonDisk{
			Mount:       d.Mount,
			TotalBytes:  d.Total,
			UsedBytes:   d.Used,
			UsedPercent: round2(d.UsedPct()),
		})
	}
	procs := make([]ProcInfo, len(snap.Procs))
	copy(procs, snap.Procs)
	sort.SliceStable(procs, func(i, j int) bool { return procs[i].CPU > procs[j].CPU })
	for _, p := range procs {
		ports := make([]int, len(p.Ports))
		copy(ports, p.Ports)
		doc.Processes = append(doc.Processes, jsonProc{
			PID:            p.PID,
			PPID:           p.PPID,
			User:           p.User,
			Name:           p.Name,
			AppPath:        p.AppPath,
			Cmd:            p.Cmd,
			CPUPercent:     round2(p.CPU),
			RSSBytes:       p.RSS,
			MemPercent:     round2(p.MemPct),
			State:          p.State,
			StateCN:        p.StateCN,
			ElapsedSeconds: round2(p.Elapsed.Seconds()),
			Ports:          ports,
		})
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "生成 JSON 失败：", err)
		os.Exit(1)
	}
	fmt.Println(string(b))
}
