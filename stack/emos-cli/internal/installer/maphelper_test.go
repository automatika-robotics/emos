package installer

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMappingHelperUnits(t *testing.T) {
	socket, service := MappingHelper{User: "alice", Socket: "/run/emos/mapping-helper.sock"}.units()
	for _, want := range []string{
		"ListenStream=/run/emos/mapping-helper.sock\n",
		"SocketUser=alice\n",
		"SocketMode=0600\n",
		"RemoveOnStop=true\n",
		"WantedBy=sockets.target\n",
	} {
		if !strings.Contains(socket, want) {
			t.Errorf("socket unit is missing %q\n--- got ---\n%s", want, socket)
		}
	}
	for _, want := range []string{
		"ExecCondition=/usr/bin/test -O /usr/local -a -O /usr/local/bin -a -O /usr/local/bin/emos\n",
		"ExecStart=/usr/local/bin/emos map helper\n",
		"CacheDirectory=emos-mapping-helper\n",
		"KillMode=process\n",
	} {
		if !strings.Contains(service, want) {
			t.Errorf("service unit is missing %q\n--- got ---\n%s", want, service)
		}
	}
	// The helper runs as root, and only on a request to its socket.
	for _, never := range []string{"User=", "[Install]"} {
		if strings.Contains(service, never) {
			t.Errorf("service unit has %q\n--- got ---\n%s", never, service)
		}
	}
}

func TestNotRootOnlyListsWhatOthersCanChange(t *testing.T) {
	dir := t.TempDir()
	open, closed := filepath.Join(dir, "open"), filepath.Join(dir, "closed")
	for path, mode := range map[string]os.FileMode{open: 0o777, closed: 0o755} {
		if err := os.Mkdir(path, mode); err != nil {
			t.Fatal(err)
		}
		os.Chmod(path, mode)
	}
	paths := mappingHelperRootOnly
	mappingHelperRootOnly = []string{open, closed, filepath.Join(dir, "missing")}
	t.Cleanup(func() { mappingHelperRootOnly = paths })

	// One others may write to is listed whoever owns it; one nobody else may
	// write to is listed unless it is root's, as it is when root runs the test.
	want := []string{open, closed}
	if os.Geteuid() == 0 {
		want = []string{open}
	}
	if got := (MappingHelper{}).NotRootOnly(); !reflect.DeepEqual(got, want) {
		t.Errorf("NotRootOnly() = %v, want %v", got, want)
	}
}
