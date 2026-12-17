package ops

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"testing"

	"github.com/snclabs/splice-cache/internal/config"
)

func fakeCgroup(t *testing.T, files map[string]string, self string) {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	selfFile := filepath.Join(t.TempDir(), "cgroup")
	os.WriteFile(selfFile, []byte(self), 0o644)
	oldRoot, oldSelf := cgroupRoot, selfCgroup
	cgroupRoot, selfCgroup = root, selfFile
	t.Cleanup(func() { cgroupRoot, selfCgroup = oldRoot, oldSelf })
}

func TestContainerMemoryDetection(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		self  string
		want  int64
	}{
		{"container, unified hierarchy", map[string]string{"memory.max": "1073741824\n"}, "0::/\n", 1 << 30},
		{"container, older hierarchy", map[string]string{"memory/memory.limit_in_bytes": "536870912\n"}, "", 512 << 20},
		{"no limit", map[string]string{"memory.max": "max\n"}, "0::/\n", 0},
		{"effectively unlimited", map[string]string{"memory/memory.limit_in_bytes": "9223372036854771712\n"}, "", 0},
		{"service in a nested group", map[string]string{"system.slice/splicecache.service/memory.max": "268435456\n", "system.slice/memory.max": "max\n"},
			"0::/system.slice/splicecache.service\n", 256 << 20},
		{"the tightest limit on the path wins", map[string]string{"a/memory.max": "100000000\n", "a/b/memory.max": "200000000\n"}, "0::/a/b\n", 100000000},
		{"nothing readable", map[string]string{}, "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fakeCgroup(t, c.files, c.self)
			if got := containerMemory(); got != c.want {
				t.Errorf("containerMemory() = %d, want %d", got, c.want)
			}
		})
	}
}

func TestApplyResources(t *testing.T) {
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(-1))
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))

	fakeCgroup(t, map[string]string{"memory.max": "1000000000\n"}, "0::/\n")
	a := ApplyResources(config.Resources{MaxMemory: "auto", CacheMemory: "auto", CPUThreads: 3})
	if a.MemoryLimit != 900000000 || a.Source != "container" || a.CacheMemory != 450000000 || a.CPUThreads != 3 {
		t.Errorf("auto under a container limit: %+v", a)
	}
	if got := debug.SetMemoryLimit(-1); got != 900000000 {
		t.Errorf("the runtime memory limit is %d", got)
	}
	a = ApplyResources(config.Resources{MaxMemory: "2GiB", CacheMemory: "256MiB"})
	if a.MemoryLimit != 2<<30 || a.Source != "configured" || a.CacheMemory != 256<<20 {
		t.Errorf("explicit sizes: %+v", a)
	}
	fakeCgroup(t, map[string]string{}, "")
	a = ApplyResources(config.Resources{MaxMemory: "auto", CacheMemory: "auto"})
	if a.MemoryLimit != 0 || a.Source != "none" || a.CacheMemory != 0 {
		t.Errorf("auto without a limit: %+v", a)
	}
}
