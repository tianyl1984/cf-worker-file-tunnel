package docker

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// docker pull 在非 TTY 下按行输出每一层的状态：
//
//	a2abf6c4d29d: Pulling fs layer
//	a2abf6c4d29d: Downloading [====>       ]  5.24MB/31.36MB
//	a2abf6c4d29d: Pull complete
//
// 解析这些行是为了让前端在几分钟的拉取过程里不至于看着像卡死了。
//
// 注意各版本给的信息不一样：老版本（classic image store）会打带字节数的
// Downloading 行，docker 29 起默认的 containerd image store 只打状态转换行。
// 所以字节数是「有就用」，层数才是两边都有的，两个一起报。
var (
	reDownloading = regexp.MustCompile(`^([0-9a-f]{6,}):\s+Downloading\s+\[[^\]]*\]\s+([0-9.]+\s*[KMGTPkmgtp]?i?B)\s*/\s*([0-9.]+\s*[KMGTPkmgtp]?i?B)`)
	reLayerStatus = regexp.MustCompile(`^([0-9a-f]{6,}):\s+(Pulling fs layer|Downloading|Verifying Checksum|Download complete|Extracting|Pull complete|Already exists)`)
)

// 层的终态：到这两个状态就不会再有下文了。
var doneStatus = map[string]bool{
	"Pull complete":  true,
	"Already exists": true,
}

// pullTracker 汇总各层的状态与下载量。
// 字节数只统计 Downloading 阶段：Extracting 是解压本地已有的数据，再计一遍会让进度倒退。
type pullTracker struct {
	// order 保持层第一次出现的顺序，只为了让 layers 的遍历稳定，不影响结果。
	order  []string
	layers map[string]*layerProgress
}

type layerProgress struct {
	current int64
	total   int64
	done    bool
}

func newPullTracker() *pullTracker {
	return &pullTracker{layers: make(map[string]*layerProgress)}
}

// feed 吃一行 docker pull 的输出，返回这行是否更新了进度。
func (t *pullTracker) feed(line string) bool {
	line = strings.TrimSpace(line)

	if m := reDownloading.FindStringSubmatch(line); m != nil {
		current, ok1 := parseSize(m[2])
		total, ok2 := parseSize(m[3])
		if !ok1 || !ok2 {
			return false
		}
		lp := t.layer(m[1])
		lp.current, lp.total = current, total
		return true
	}

	m := reLayerStatus.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	lp := t.layer(m[1])
	if !doneStatus[m[2]] {
		// 只是登记这一层的存在（Pulling fs layer 之类），层数分母变了也算进度更新
		return true
	}
	if lp.done {
		return false
	}
	lp.done = true
	// 进度行是采样输出的，最后一次不一定正好等于总量，这里补齐
	lp.current = lp.total
	return true
}

func (t *pullTracker) layer(id string) *layerProgress {
	if lp, ok := t.layers[id]; ok {
		return lp
	}
	lp := &layerProgress{}
	t.layers[id] = lp
	t.order = append(t.order, id)
	return lp
}

// sum 返回累计的已下载与总字节数。docker 没给字节数时两个都是 0。
// 总量只包含已经开始下载的层，所以拉取初期会一边涨一边跑，这是 docker 输出本身的限制。
func (t *pullTracker) sum() (transferred, total int64) {
	for _, id := range t.order {
		lp := t.layers[id]
		transferred += lp.current
		total += lp.total
	}
	return transferred, total
}

// detail 返回给人看的一句话，例如「已拉取 3/7 层」。还没识别出层时返回空串。
func (t *pullTracker) detail() string {
	if len(t.order) == 0 {
		return ""
	}
	done := 0
	for _, id := range t.order {
		if t.layers[id].done {
			done++
		}
	}
	return fmt.Sprintf("已拉取 %d/%d 层", done, len(t.order))
}

// sizeUnits docker 用的是十进制单位（kB/MB/GB），顺带认一下二进制写法。
var sizeUnits = map[string]int64{
	"b":   1,
	"kb":  1000,
	"mb":  1000 * 1000,
	"gb":  1000 * 1000 * 1000,
	"tb":  1000 * 1000 * 1000 * 1000,
	"kib": 1 << 10,
	"mib": 1 << 20,
	"gib": 1 << 30,
	"tib": 1 << 40,
}

// parseSize 把 "31.36MB" 这种人类可读的大小转成字节数。
func parseSize(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, func(r rune) bool {
		return r != '.' && (r < '0' || r > '9')
	})
	if i <= 0 {
		return 0, false
	}
	value, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0, false
	}
	unit, ok := sizeUnits[strings.ToLower(strings.TrimSpace(s[i:]))]
	if !ok {
		return 0, false
	}
	return int64(value * float64(unit)), true
}
