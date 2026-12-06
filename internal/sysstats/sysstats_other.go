//go:build !linux

package sysstats

import "runtime"

// Stats 与 Linux 版本保持相同 JSON 结构；非 Linux 只用于本地测试/构建。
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

// Collect 在非 Linux 平台返回空指标，保证测试/交叉编译可用。
func Collect() Stats { return Stats{CPUCount: runtime.NumCPU()} }
