package state

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	clockTicksPerSecond = 100
	startTimeAfterName  = 19
)

func startOf(pid int) processStart {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return processStart{}
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) <= startTimeAfterName {
		return processStart{}
	}
	ticks, err := strconv.ParseInt(fields[startTimeAfterName], 10, 64)
	if err != nil {
		return processStart{}
	}
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return processStart{}
	}
	return processStart{
		identity: strings.TrimSpace(string(bootID)) + ":" + strconv.FormatInt(ticks, 10),
		at:       bootTime().Add(time.Duration(ticks) * time.Second / clockTicksPerSecond),
	}
}

func bootTime() time.Time {
	stat, _ := os.ReadFile("/proc/stat")
	for _, line := range strings.Split(string(stat), "\n") {
		if value, found := strings.CutPrefix(line, "btime "); found {
			seconds, _ := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			return time.Unix(seconds, 0)
		}
	}
	return time.Time{}
}
