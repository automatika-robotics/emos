package runner

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// onlineCPUsFile lists the cores the kernel has online, whatever this
// process's own CPU mask allows.
var onlineCPUsFile = "/sys/devices/system/cpu/online"

// CheckCPUs validates a CPU list such as "4", "4,5" or "0-3,6" and returns it
// in the form taskset takes. Empty means no placement.
func CheckCPUs(list string) (string, error) {
	if strings.TrimSpace(list) == "" {
		return "", nil
	}
	cpus, err := parseCPUList(list)
	if err != nil {
		return "", fmt.Errorf("--cpus %q: %w; use core numbers such as 4, 4,5 or 0-3", list, err)
	}
	if data, err := os.ReadFile(onlineCPUsFile); err == nil {
		online, err := parseCPUList(strings.TrimSpace(string(data)))
		if err == nil {
			have := map[int]bool{}
			for _, c := range online {
				have[c] = true
			}
			for _, c := range cpus {
				if !have[c] {
					return "", fmt.Errorf("--cpus %q: core %d is not online on this machine (online: %s)",
						list, c, strings.TrimSpace(string(data)))
				}
			}
		}
	}
	parts := make([]string, len(cpus))
	for i, c := range cpus {
		parts[i] = strconv.Itoa(c)
	}
	return strings.Join(parts, ","), nil
}

// parseCPUList reads the kernel's CPU list format into sorted, distinct cores.
func parseCPUList(list string) ([]int, error) {
	seen := map[int]bool{}
	for _, part := range strings.Split(list, ",") {
		part = strings.TrimSpace(part)
		lo, hi, isRange := strings.Cut(part, "-")
		first, err := strconv.Atoi(strings.TrimSpace(lo))
		if err != nil || first < 0 {
			return nil, fmt.Errorf("%q is not a core number", part)
		}
		last := first
		if isRange {
			last, err = strconv.Atoi(strings.TrimSpace(hi))
			if err != nil || last < first {
				return nil, fmt.Errorf("%q is not a core range", part)
			}
		}
		for c := first; c <= last; c++ {
			seen[c] = true
		}
	}
	cpus := make([]int, 0, len(seen))
	for c := range seen {
		cpus = append(cpus, c)
	}
	sort.Ints(cpus)
	return cpus, nil
}
