package httpapi

import (
	"testing"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
)

func TestStoreCreateAndSource(t *testing.T) {
	s := NewStore(time.Hour)
	now := time.Now()

	state, created := s.Create(&protocol.Task{TaskID: "a", URL: "https://a.com/f.zip"}, now)
	if !created {
		t.Fatal("首次登记应返回 created=true")
	}
	if state.Type != protocol.TypeTaskURL || state.Source != "https://a.com/f.zip" {
		t.Errorf("url 任务的快照不对: %+v", state)
	}

	if _, created := s.Create(&protocol.Task{TaskID: "a", URL: "https://b.com/g.zip"}, now); created {
		t.Error("同 task_id 再次登记应返回 created=false")
	}

	state, _ = s.Create(&protocol.Task{TaskID: "b", Type: protocol.TypeTaskDocker, Image: " nginx:1.27 "}, now)
	if state.Type != protocol.TypeTaskDocker || state.Source != "nginx:1.27" {
		t.Errorf("docker 任务的快照不对: %+v", state)
	}
}

func TestStoreTerminalStateWins(t *testing.T) {
	s := NewStore(time.Hour)
	now := time.Now()
	s.Create(&protocol.Task{TaskID: "a", URL: "https://a.com/f.zip"}, now)

	s.applyResult(protocol.Result{TaskID: "a", OK: true, URL: "https://cdn/f.zip", Size: 100}, now)
	// 终态之后迟到的进度不该把状态拉回 running
	s.applyProgress(protocol.Progress{TaskID: "a", Stage: protocol.StageUpload, Transferred: 1, Total: 100}, now)

	state, _ := s.Get("a")
	if state.Status != StatusSuccess {
		t.Fatalf("状态应保持 success, 得到 %s", state.Status)
	}
	if state.Transferred != 100 || state.Total != 100 {
		t.Errorf("成功后进度应补满, 得到 %d/%d", state.Transferred, state.Total)
	}

	// 终态之后也不能再标记取消
	if s.MarkCanceled("a", now) {
		t.Error("已结束的任务不该能标记取消")
	}
}

func TestStoreSweep(t *testing.T) {
	s := NewStore(time.Minute)
	start := time.Now()
	s.Create(&protocol.Task{TaskID: "done", URL: "https://a.com/f.zip"}, start)
	s.Create(&protocol.Task{TaskID: "running", URL: "https://a.com/g.zip"}, start)
	s.applyResult(protocol.Result{TaskID: "done", OK: true}, start)

	later := start.Add(2 * time.Minute)
	list := s.List(later)
	if len(list) != 1 || list[0].TaskID != "running" {
		t.Fatalf("超过 TTL 的终态任务应被清掉, 剩下 %+v", list)
	}
	if _, ok := s.Get("done"); ok {
		t.Error("被清掉的任务不该还查得到")
	}
}

func TestStoreListOrder(t *testing.T) {
	s := NewStore(time.Hour)
	base := time.Now()
	s.Create(&protocol.Task{TaskID: "old", URL: "u"}, base)
	s.Create(&protocol.Task{TaskID: "mid", URL: "u"}, base.Add(time.Second))
	s.Create(&protocol.Task{TaskID: "new", URL: "u"}, base.Add(2*time.Second))

	list := s.List(base.Add(3 * time.Second))
	want := []string{"new", "mid", "old"}
	for i, id := range want {
		if list[i].TaskID != id {
			t.Fatalf("列表应按创建时间倒序, 得到 %+v", list)
		}
	}
}

func TestStoreSendPayloadBadType(t *testing.T) {
	s := NewStore(time.Hour)
	if err := s.SendPayload(protocol.TypeProgress, "不是 Progress"); err == nil {
		t.Error("载荷类型不对时应返回错误")
	}
	if err := s.SendPayload(protocol.TypeHello, nil); err != nil {
		t.Errorf("用不到的消息类型应被忽略, 得到 %v", err)
	}
}
