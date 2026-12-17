package ops

import (
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/snclabs/splice-cache/internal/config"
)

// Applied is what the resource settings resolved to on this host.
type Applied struct {
	CPUThreads  int    `json:"cpu_threads"`
	MemoryLimit int64  `json:"memory_limit_bytes"` // 0: none
	CacheMemory int64  `json:"cache_memory_bytes"` // 0: none
	Source      string `json:"memory_limit_source"`
}

// Where the control-group files are read from; tests point these elsewhere.
var (
	cgroupRoot = "/sys/fs/cgroup"
	selfCgroup = "/proc/self/cgroup"
)

// containerMemory returns the memory limit imposed on this process by its
// container or service manager, or 0 when there is none or it cannot be read.
func containerMemory() int64 {
	read := func(path string) int64 {
		raw, err := os.ReadFile(path)
		if err != nil {
			return 0
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil || n <= 0 || n >= 1<<60 {
			return 0 // "max", unreadable, or effectively unlimited
		}
		return n
	}
	limit := int64(0)
	tighten := func(n int64) {
		if n > 0 && (limit == 0 || n < limit) {
			limit = n
		}
	}
	// Inside a container the limit sits at the root of the visible hierarchy.
	tighten(read(cgroupRoot + "/memory.max"))
	tighten(read(cgroupRoot + "/memory/memory.limit_in_bytes"))
	// A service manager on a plain host places the process in a nested
	// group; the limit may be set there or on any ancestor.
	if raw, err := os.ReadFile(selfCgroup); err == nil {
		for _, line := range strings.Fields(string(raw)) {
			if !strings.HasPrefix(line, "0::") {
				continue
			}
			for dir := line[3:]; dir != "" && dir != "/"; dir = parentDir(dir) {
				tighten(read(cgroupRoot + dir + "/memory.max"))
			}
		}
	}
	return limit
}

func parentDir(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i <= 0 {
		return ""
	}
	return p[:i]
}

// ApplyResources applies the process-wide caps: scheduler threads and the
// soft memory limit. "auto" follows the container's limit when there is one.
func ApplyResources(r config.Resources) Applied {
	var a Applied
	if r.CPUThreads > 0 {
		runtime.GOMAXPROCS(r.CPUThreads)
	}
	a.CPUThreads = runtime.GOMAXPROCS(0)

	switch r.MaxMemory {
	case "auto":
		if limit := containerMemory(); limit > 0 {
			// Leave headroom for stacks, buffers and the kernel's own accounting.
			a.MemoryLimit, a.Source = limit/10*9, "container"
		} else {
			a.Source = "none"
		}
	default:
		a.MemoryLimit, _ = config.ParseSize(r.MaxMemory)
		a.Source = "configured"
		if a.MemoryLimit == 0 {
			a.Source = "none"
		}
	}
	if a.MemoryLimit > 0 {
		debug.SetMemoryLimit(a.MemoryLimit)
	}
	switch r.CacheMemory {
	case "auto":
		a.CacheMemory = a.MemoryLimit / 2
	default:
		a.CacheMemory, _ = config.ParseSize(r.CacheMemory)
	}
	return a
}
