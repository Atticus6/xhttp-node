package usage

import "testing"

func TestTracker(t *testing.T) {
	tr := New()
	if !tr.Empty() {
		t.Fatal("新 tracker 应为空")
	}
	tr.Add("u1", 10, 20)
	tr.Add("u1", 1, 2)
	tr.Add("u2", 3, 4)
	if tr.Empty() {
		t.Fatal("不应为空")
	}
	reports := tr.Snapshot()
	if len(reports) != 1 {
		t.Fatalf("reports = %+v", reports)
	}
	if reports[0].Users["u1"].Upload != 11 || reports[0].Users["u1"].Download != 22 {
		t.Fatalf("u1 = %+v", reports[0].Users["u1"])
	}
	if reports[0].Users["u2"].Upload != 3 {
		t.Fatalf("u2 = %+v", reports[0].Users["u2"])
	}
	tr.Clear()
	if !tr.Empty() {
		t.Fatal("Clear 后应为空")
	}
}
