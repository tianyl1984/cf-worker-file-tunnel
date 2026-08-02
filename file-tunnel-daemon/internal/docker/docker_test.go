package docker

import "testing"

func TestFilename(t *testing.T) {
	cases := []struct {
		image string
		want  string
	}{
		{"nginx", "nginx_latest.tar"},
		{"nginx:1.27", "nginx_1.27.tar"},
		{"library/nginx:1.27-alpine", "nginx_1.27-alpine.tar"},
		{"ghcr.io/org/app:v1.2", "app_v1.2.tar"},
		// registry 带端口，冒号不是标签分隔符
		{"registry.local:5000/team/app", "app_latest.tar"},
		{"registry.local:5000/team/app:dev", "app_dev.tar"},
		{"nginx@sha256:abcdef0123456789abcdef", "nginx_sha256-abcdef012345.tar"},
	}
	for _, c := range cases {
		if got := Filename(c.image); got != c.want {
			t.Errorf("Filename(%q) = %q, 期望 %q", c.image, got, c.want)
		}
	}
}

func TestValidateImage(t *testing.T) {
	ok := []string{"nginx", "nginx:1.27", "ghcr.io/org/app:v1", "registry.local:5000/a/b@sha256:abc"}
	for _, s := range ok {
		if err := ValidateImage(s); err != nil {
			t.Errorf("ValidateImage(%q) 应通过, 得到 %v", s, err)
		}
	}
	// 以 - 开头会被 docker 当成参数；空格、引号、中文都不该出现在镜像引用里
	bad := []string{"", "--help", "-rm", "nginx latest", "nginx;rm -rf /", "镜像"}
	for _, s := range bad {
		if err := ValidateImage(s); err == nil {
			t.Errorf("ValidateImage(%q) 应失败", s)
		}
	}
}

func TestParseSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"539.6kB", 539600, true},
		{"31.36MB", 31360000, true},
		{"1.2GB", 1200000000, true},
		{"512B", 512, true},
		{"2MiB", 2 << 20, true},
		{"abc", 0, false},
		{"12", 0, false},
	}
	for _, c := range cases {
		got, ok := parseSize(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parseSize(%q) = (%d, %v), 期望 (%d, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

// 老版本 docker（classic image store）会打带字节数的 Downloading 行
func TestPullTrackerWithBytes(t *testing.T) {
	tr := newPullTracker()

	// 镜像级的行不该被当成层
	if tr.feed("1.27: Pulling from library/nginx") {
		t.Error("Pulling from 行不应更新进度")
	}

	if !tr.feed("a2abf6c4d29d: Downloading [====>      ]  5MB/20MB") {
		t.Fatal("Downloading 行应更新进度")
	}
	if !tr.feed("b1babf6c4d29: Downloading [==>        ]  1MB/10MB") {
		t.Fatal("Downloading 行应更新进度")
	}
	if got, total := tr.sum(); got != 6_000_000 || total != 30_000_000 {
		t.Errorf("sum() = (%d, %d), 期望 (6000000, 30000000)", got, total)
	}

	// Extracting 是解压本地数据，字节数重复计入会让进度倒退
	tr.feed("a2abf6c4d29d: Extracting [=>         ]  1MB/20MB")
	if got, _ := tr.sum(); got != 6_000_000 {
		t.Errorf("Extracting 不应改变已下载字节数, sum = %d", got)
	}

	// 终态把该层补到 100%：进度行是采样的，最后一次不一定正好等于总量
	if !tr.feed("a2abf6c4d29d: Pull complete") {
		t.Fatal("Pull complete 行应更新进度")
	}
	if got, total := tr.sum(); got != 21_000_000 || total != 30_000_000 {
		t.Errorf("sum() = (%d, %d), 期望 (21000000, 30000000)", got, total)
	}
	if got := tr.detail(); got != "已拉取 1/2 层" {
		t.Errorf("detail() = %q, 期望 %q", got, "已拉取 1/2 层")
	}
}

// docker 29 起默认的 containerd image store 只打状态转换行，没有字节数，
// 这时只能靠层数让用户看出还在动。样本取自 docker 29.4 的真实输出
func TestPullTrackerLayersOnly(t *testing.T) {
	tr := newPullTracker()
	lines := []string{
		"latest: Pulling from ddn-k8s/docker.io/library/nginx",
		"3122471704d5: Pulling fs layer",
		"24b3fdc4d1e3: Pulling fs layer",
		"095d327c79ae: Pulling fs layer",
		"3122471704d5: Download complete",
		"24b3fdc4d1e3: Download complete",
		"095d327c79ae: Download complete",
		"3122471704d5: Pull complete",
		"24b3fdc4d1e3: Pull complete",
	}
	for _, line := range lines {
		tr.feed(line)
	}

	// docker 没给字节数，这里就该老实报 0，让上层显示成「总量未知」
	if got, total := tr.sum(); got != 0 || total != 0 {
		t.Errorf("sum() = (%d, %d), 没有字节数时应为 (0, 0)", got, total)
	}
	if got := tr.detail(); got != "已拉取 2/3 层" {
		t.Errorf("detail() = %q, 期望 %q", got, "已拉取 2/3 层")
	}

	// Already exists 也是终态（层本来就在本地）
	tr.feed("095d327c79ae: Already exists")
	if got := tr.detail(); got != "已拉取 3/3 层" {
		t.Errorf("detail() = %q, 期望 %q", got, "已拉取 3/3 层")
	}
}

// 镜像本地已是最新时 docker 一行层信息都不打，这时没有可报的进度
func TestPullTrackerNoLayers(t *testing.T) {
	tr := newPullTracker()
	tr.feed("Status: Image is up to date for nginx:latest")
	if got := tr.detail(); got != "" {
		t.Errorf("detail() = %q, 没有层信息时应为空串", got)
	}
}

func TestTailWriter(t *testing.T) {
	w := newTailWriter(8)
	if w.suffix() != "" {
		t.Errorf("空缓冲的 suffix 应为空串, 得到 %q", w.suffix())
	}
	w.Write([]byte("0123456789"))
	w.Write([]byte("abc"))
	if got := w.suffix(); got != ": 56789abc" {
		t.Errorf("suffix() = %q, 期望 %q", got, ": 56789abc")
	}
}
