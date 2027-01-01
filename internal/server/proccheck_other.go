//go:build !windows

// proccheck_other.go —— W-A T2 查岗 helper 非 Windows 实现（/proc 面——proc_unix.go
// 先例同源：目录存在判活+starttime/btime 换算创建时刻；GOOS=linux 交叉编译红线
// 的另一侧）。store 层零触碰。
package server

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// clockTicks jiffies 频率（/proc stat starttime 单位——Linux 用户态惯例 CLK_TCK=100；
// 非 Linux unix 平台 /proc/stat 可能缺席，btime 读失败=创建时刻不可读路径兜底）。
const clockTicks = 100

// probeProcInfoImpl 查岗实现：/proc/<pid> 目录存在判活（优雅退出的进程目录即时消散）；
// 创建时刻=/proc/stat btime（boot epoch 秒）+ /proc/<pid>/stat 第 22 字段 starttime
// jiffies 换算。任一文件不可读=活但时刻不可读（零值——调用方降级 residual）。
func probeProcInfoImpl(pid int) (time.Time, bool) {
	dir := "/proc/" + strconv.Itoa(pid)
	if _, err := os.Stat(dir); err != nil {
		return time.Time{}, false // 目录不存在=进程已死
	}
	btime := readBootTime()
	if btime == 0 {
		return time.Time{}, true // 活但 boot 时刻不可读——时刻通道降级
	}
	raw, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return time.Time{}, true
	}
	// stat 第 22 字段 starttime；comm 字段可含空格与括号——从最后一个 ')' 后切分。
	s := string(raw)
	idx := strings.LastIndexByte(s, ')')
	if idx < 0 || idx+2 > len(s) {
		return time.Time{}, true
	}
	fields := strings.Fields(s[idx+2:])
	const starttimeField = 20 // 去掉 pid(1) 与 comm(2) 后 starttime=原第 22 字段
	if len(fields) <= starttimeField {
		return time.Time{}, true
	}
	ticks, err := strconv.ParseFloat(fields[starttimeField], 64)
	if err != nil {
		return time.Time{}, true
	}
	createdAt := time.Unix(btime+int64(ticks/clockTicks), 0).UTC()
	return createdAt, true
}

// readBootTime /proc/stat btime 行（系统 boot 时刻 epoch 秒）；不可读=0。
func readBootTime() int64 {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err == nil {
				return n
			}
		}
	}
	return 0
}
