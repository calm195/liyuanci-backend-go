//go:build linux || darwin

package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// 不执行外部命令。常驻与峰值分别记录，缺失的宿主指标保持缺测。
func sampleHost(journal string) map[string]int64 {
	fields := make(map[string]int64)
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		fields["cpu_us"] = (usage.Utime.Nano() + usage.Stime.Nano()) / 1000
		peak := int64(usage.Maxrss)
		if runtime.GOOS == "linux" {
			peak *= 1024
		}
		fields["peak_rss_bytes"] = peak
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(".", &fs) == nil {
		fields["available_bytes"] = int64(fs.Bavail) * int64(fs.Bsize)
	}
	// 临时文件在账本同目录发布，其可用空间可能与程序工作目录不同。
	if journal != "" && syscall.Statfs(filepath.Dir(journal), &fs) == nil {
		fields["journal_available_bytes"] = int64(fs.Bavail) * int64(fs.Bsize)
	}
	if runtime.GOOS == "linux" {
		sampleLinux(fields)
	}
	return fields
}

// Linux 的进程常驻页和 cgroup v2 事件分别来自两个只读文件。
func sampleLinux(fields map[string]int64) {
	if stat, e := os.ReadFile("/proc/self/statm"); e == nil {
		parts := strings.Fields(string(stat))
		if len(parts) > 1 {
			if pages, e := strconv.ParseInt(parts[1], 10, 64); e == nil {
				fields["rss_bytes"] = pages * int64(os.Getpagesize())
			}
		}
	}
	if data, e := os.ReadFile("/sys/fs/cgroup/memory.events"); e == nil {
		for _, line := range strings.Split(string(data), "\n") {
			pair := strings.Fields(line)
			if len(pair) == 2 && (pair[0] == "oom_kill" || pair[0] == "high" || pair[0] == "max") {
				if n, e := strconv.ParseInt(pair[1], 10, 64); e == nil {
					fields["memory_"+pair[0]] = n
				}
			}
		}
	}
}
