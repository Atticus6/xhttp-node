//go:build linux

// Package sysstats 采集节点自身的 CPU/内存/磁盘/负载/连接数信息。
// 子节点通过 NodeLink STATS 帧上报，主节点只保存最新快照与短历史。
package sysstats

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Stats 是一次系统指标快照；容量单位为字节，速率为字节/秒。
type Stats struct {
	CPUPct       float64 `json:"cpu_pct"`
	MemTotal     uint64  `json:"mem_total"`
	MemUsed      uint64  `json:"mem_used"`
	MemAvailable uint64  `json:"mem_available"`
	SwapTotal    uint64  `json:"swap_total"`
	SwapUsed     uint64  `json:"swap_used"`
	DiskTotal    uint64  `json:"disk_total"`
	DiskUsed     uint64  `json:"disk_used"`
	DiskFree     uint64  `json:"disk_free"`
	Load1        float64 `json:"load1"`
	Load5        float64 `json:"load5"`
	Load15       float64 `json:"load15"`
	Uptime       uint64  `json:"uptime"`
	CPUCount     int     `json:"cpu_count"`
	Processes    int     `json:"processes"`
	TCPConns     int     `json:"tcp_conns"`
	UDPConns     int     `json:"udp_conns"`
	NetRxBytes   uint64  `json:"net_rx_bytes"`
	NetTxBytes   uint64  `json:"net_tx_bytes"`
	UploadBps    float64 `json:"upload_bps"`
	DownloadBps  float64 `json:"download_bps"`
}

type cpuTimes struct {
	total uint64
	idle  uint64
}

var state struct {
	mu     sync.Mutex
	have   bool
	at     time.Time
	cpu    cpuTimes
	rx, tx uint64
}

// Collect 读取 /proc 与根文件系统指标。读取失败时对应字段为 0。
// 同一进程内应只由一个采集循环调用，内部用锁保护上次采样值。
func Collect() Stats {
	state.mu.Lock()
	defer state.mu.Unlock()

	now := time.Now()
	out := Stats{CPUCount: runtime.NumCPU()}
	var swapFree uint64
	out.MemTotal, out.MemAvailable, out.SwapTotal, swapFree = memInfo()
	if out.MemTotal >= out.MemAvailable {
		out.MemUsed = out.MemTotal - out.MemAvailable
	}
	if out.SwapTotal >= swapFree {
		out.SwapUsed = out.SwapTotal - swapFree
	}
	out.DiskTotal, out.DiskUsed, out.DiskFree = diskInfo("/")
	out.Load1, out.Load5, out.Load15 = loadAvg()
	out.Uptime = uptime()
	out.Processes = countProcesses()
	out.TCPConns, out.UDPConns = countSockets()
	cpu := readCPU()
	out.NetRxBytes, out.NetTxBytes = netBytes()

	if state.have {
		elapsed := now.Sub(state.at).Seconds()
		if elapsed > 0 {
			if d := cpu.total - state.cpu.total; d > 0 {
				idle := cpu.idle - state.cpu.idle
				out.CPUPct = 100 * float64(d-idle) / float64(d)
			}
			if out.NetRxBytes >= state.rx {
				out.UploadBps = float64(out.NetRxBytes-state.rx) / elapsed
			}
			if out.NetTxBytes >= state.tx {
				out.DownloadBps = float64(out.NetTxBytes-state.tx) / elapsed
			}
		}
	}
	state.have = true
	state.at = now
	state.cpu = cpu
	state.rx = out.NetRxBytes
	state.tx = out.NetTxBytes
	return out
}

func memInfo() (total, available, swapTotal, swapFree uint64) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, 0, 0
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
	swapTotal = values["SwapTotal"]
	swapFree = values["SwapFree"]
	return total, available, swapTotal, swapFree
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

func readCPU() cpuTimes {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuTimes{}
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 9 {
			return cpuTimes{}
		}
		var values [8]uint64
		for i := 0; i < 8; i++ {
			values[i], _ = strconv.ParseUint(fields[i+1], 10, 64)
		}
		// user nice system idle iowait irq softirq steal
		total := values[0] + values[1] + values[2] + values[3] + values[4] + values[5] + values[6] + values[7]
		return cpuTimes{total: total, idle: values[3] + values[4]}
	}
	return cpuTimes{}
}

func countProcesses() int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "" {
			continue
		}
		ok := true
		for i := 0; i < len(name); i++ {
			if name[i] < '0' || name[i] > '9' {
				ok = false
				break
			}
		}
		if ok {
			count++
		}
	}
	return count
}

func countSockets() (tcp, udp int) {
	for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		tcp += countProcLines(file)
	}
	for _, file := range []string{"/proc/net/udp", "/proc/net/udp6"} {
		udp += countProcLines(file)
	}
	return tcp, udp
}

func countProcLines(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) <= 1 {
		return 0
	}
	return len(lines) - 1
}

func netBytes() (rx, tx uint64) {
	data, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			continue
		}
		iface := strings.TrimSpace(line[:idx])
		if iface == "" || iface == "lo" {
			continue
		}
		fields := strings.Fields(line[idx+1:])
		if len(fields) < 9 {
			continue
		}
		rxBytes, _ := strconv.ParseUint(fields[0], 10, 64)
		txBytes, _ := strconv.ParseUint(fields[8], 10, 64)
		rx += rxBytes
		tx += txBytes
	}
	return rx, tx
}
