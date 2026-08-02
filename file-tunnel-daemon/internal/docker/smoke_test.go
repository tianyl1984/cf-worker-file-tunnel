package docker

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/config"
	"github.com/tianyl1984/cf-worker-file-tunnel/file-tunnel-daemon/internal/protocol"
)

// TestFetchAgainstRealDocker 真的跑一遍 pull + save。
// 需要本机有 docker，且能连上镜像所在的 registry，所以默认跳过，用 FTD_TEST_DOCKER=1 打开：
//
//	FTD_TEST_DOCKER=1 go test ./internal/docker/ -run RealDocker -v
//
// docker hub 连不上时用 FTD_TEST_DOCKER_IMAGE 换成够得着的小镜像。
func TestFetchAgainstRealDocker(t *testing.T) {
	if os.Getenv("FTD_TEST_DOCKER") == "" {
		t.Skip("需要 docker 与网络，设 FTD_TEST_DOCKER=1 打开")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("本机没有 docker")
	}
	image := os.Getenv("FTD_TEST_DOCKER_IMAGE")
	if image == "" {
		image = "hello-world:latest"
	}

	p := New(config.DockerConfig{
		Enabled:     true,
		Binary:      "docker",
		PullTimeout: config.Duration(5 * time.Minute),
		SaveTimeout: config.Duration(5 * time.Minute),
	})
	ctx := context.Background()
	if err := p.Probe(ctx); err != nil {
		t.Skipf("docker 用不了: %v", err)
	}

	stages := map[string]bool{}
	res, err := p.Fetch(ctx, FetchInput{
		Image:            image,
		TempDir:          t.TempDir(),
		ProgressInterval: time.Millisecond,
		OnProgress: func(stage string, transferred, total int64, detail string) {
			stages[stage] = true
			t.Logf("progress stage=%s %d/%d %s", stage, transferred, total, detail)
		},
	})
	if err != nil {
		t.Fatalf("Fetch 失败: %v", err)
	}
	defer res.Cleanup()

	info, err := os.Stat(res.Path)
	if err != nil {
		t.Fatalf("产物不存在: %v", err)
	}
	if info.Size() != res.Size || res.Size == 0 {
		t.Errorf("Size = %d, 实际文件 %d", res.Size, info.Size())
	}
	if res.ContentType != tarContentType {
		t.Errorf("ContentType = %q, 期望 %q", res.ContentType, tarContentType)
	}
	if !stages[protocol.StageSave] {
		t.Error("没有收到 save 阶段的进度回报")
	}
	// 产物得是能被 docker 认出来的 tar
	if out, err := exec.Command("tar", "-tf", res.Path).Output(); err != nil || len(out) == 0 {
		t.Errorf("产物不是合法 tar: %v", err)
	}
}
