//go:build linux

// Package sysstats 采集节点自身的 CPU/内存/磁盘/负载信息。
// 子节点通过 NodeLink STATS 帧上报，主节点只保存最新快照。
package sysstats

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// Stats 是一次系统指标快照，所有容量单位为字节。
type Stats struct {
	MemTotal     uint64  `json:"mem_total"`
	MemUsed      uint64  `json:"mem_used"`
	MemAvailable uint64  `json:"mem_available"`
	DiskTotal    uint64  `json:"disk_total"`
	DiskUsed     uint64  `json:"disk_used"`
	DiskFree     uint64  `json:"disk_free"`
	Load1        float64 `json:"load1"`
	Load5        float64 `json:"load5"`
	Load15       float64 `json:"load15"`
	Uptime       uint64  `json:"uptime"`
	CPUCount     int     `json:"cpu_count"`
}

// Collect 读取 /proc 与根文件系统指标。读取失败时对应字段为 0，
// 不影响其它字段，也不阻塞 NodeLink。
func Collect() Stats {
	out := Stats{CPUCount: runtime.NumCPU()}
	out.MemTotal, out.MemAvailable = memInfo()
	if out.MemTotal >= out.MemAvailable {
		out.MemUsed = out.MemTotal - out.MemAvailable
	}
	out.DiskTotal, out.DiskUsed, out.DiskFree = diskInfo("/")
	out.Load1, out.Load5, out.Load15 = loadAvg()
	out.Uptime = uptime()
	return out
}

func memInfo() (total, available uint64) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	values := make(map[string]uint64, 8)
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		values[key] = value * 1024 // /proc/meminfo 单位为 kB
	}
	total = values["MemTotal"]
	available = values["MemAvailable"]
	if available == 0 {
		available = values["MemFree"] + values["Buffers"] + values["Cached"]
	}
	return total, available
}

func diskInfo(path string) (total, used, free uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, 0
	}
	bsize := uint64(st.Bsize)
	total = st.Blocks * bsize
	free = st.Bavail * bsize
	if st.Bfree <= st.Blocks {
		used = (st.Blocks - st.Bfree) * bsize
	}
	return total, used, free
}

func loadAvg() (one, five, fifteen float64) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, 0, 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return 0, 0, 0
	}
	one, _ = strconv.ParseFloat(fields[0], 64)
	five, _ = strconv.ParseFloat(fields[1], 64)
	fifteen, _ = strconv.ParseFloat(fields[2], 64)
	return one, five, fifteen
}

func uptime() uint64 {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}
	seconds, _ := strconv.ParseFloat(fields[0], 64)
	if seconds < 0 {
		return 0
	}
	return uint64(seconds)
}
