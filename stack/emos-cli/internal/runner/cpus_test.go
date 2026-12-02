package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckCPUsAcceptsTheKernelListFormat(t *testing.T) {
	onlineCPUsFile = filepath.Join(t.TempDir(), "online")
	os.WriteFile(onlineCPUsFile, []byte("0-7\n"), 0o644)
	defer func() { onlineCPUsFile = "/sys/devices/system/cpu/online" }()

	for in, want := range map[string]string{
		"":          "",
		"4":         "4",
		"5,4,4":     "4,5",
		"0-3":       "0,1,2,3",
		" 0-1 , 6 ": "0,1,6",
	} {
		got, err := CheckCPUs(in)
		if err != nil || got != want {
			t.Errorf("CheckCPUs(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"a", "-1", "3-1", "4-", ",", "8", "4,9"} {
		if got, err := CheckCPUs(bad); err == nil {
			t.Errorf("CheckCPUs(%q) = %q, want an error", bad, got)
		}
	}
}

func TestCheckCPUsWithoutTheOnlineList(t *testing.T) {
	onlineCPUsFile = filepath.Join(t.TempDir(), "missing")
	defer func() { onlineCPUsFile = "/sys/devices/system/cpu/online" }()
	if got, err := CheckCPUs("12"); err != nil || got != "12" {
		t.Errorf("CheckCPUs = %q, %v; want the list unchecked", got, err)
	}
}
