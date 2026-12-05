// Package usage 按用户和小时汇总子节点 XHTTP 直连流量，供 NodeLink 上报。
package usage

import (
	"sort"
	"sync"
	"time"
)

// Traffic 是一个用户的上传/下载字节数。
type Traffic struct {
	Upload   uint64 `json:"upload"`
	Download uint64 `json:"download"`
}

// Report 是一个小时的用量。
type Report struct {
	Hour  int64              `json:"hour"`
	Users map[string]Traffic `json:"users"`
}

// Tracker 是并发安全的按小时/用户累计器。
type Tracker struct {
	mu     sync.Mutex
	byHour map[int64]map[string]Traffic
}

// New 创建 Tracker。
func New() *Tracker {
	return &Tracker{byHour: make(map[int64]map[string]Traffic)}
}

// Add 累加一个用户在当前小时的上传/下载。
func (t *Tracker) Add(uuid string, upload, download uint64) {
	if uuid == "" || (upload == 0 && download == 0) {
		return
	}
	hour := time.Now().UTC().Truncate(time.Hour).Unix()
	t.mu.Lock()
	users := t.byHour[hour]
	if users == nil {
		users = make(map[string]Traffic)
		t.byHour[hour] = users
	}
	users[uuid] = Traffic{
		Upload:   users[uuid].Upload + upload,
		Download: users[uuid].Download + download,
	}
	t.mu.Unlock()
}

// Snapshot 返回所有待上报小时，按小时升序。
func (t *Tracker) Snapshot() []Report {
	t.mu.Lock()
	defer t.mu.Unlock()
	reports := make([]Report, 0, len(t.byHour))
	for hour, users := range t.byHour {
		copied := make(map[string]Traffic, len(users))
		for uuid, traffic := range users {
			copied[uuid] = traffic
		}
		reports = append(reports, Report{Hour: hour, Users: copied})
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].Hour < reports[j].Hour })
	return reports
}

// Clear 清空已成功上报的累计值。
func (t *Tracker) Clear() {
	t.mu.Lock()
	t.byHour = make(map[int64]map[string]Traffic)
	t.mu.Unlock()
}

// Empty 返回当前是否没有待上报数据。
func (t *Tracker) Empty() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.byHour) == 0
}
