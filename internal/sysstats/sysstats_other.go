//go:build !linux

package sysstats

import "runtime"

// Stats 与 Linux 版本保持相同 JSON 结构；非 Linux 只用于本地测试/构建。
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

// Collect 在非 Linux 平台返回空指标，保证测试/交叉编译可用。
func Collect() Stats { return Stats{CPUCount: runtime.NumCPU()} }
