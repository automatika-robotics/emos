package mapping

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// rootDecl is a robot whose mapping commands escalate, all but export.
func rootDecl(store string) *Declaration {
	d := vendorDecl(store)
	d.Vendor.Start = []string{"sudo", "drmap", "mapping", "-s", "-n", "{name}", "-b"}
	d.Vendor.Stop = []string{"sudo", "drmap", "stop_mapping"}
	d.Vendor.Environments = map[string][]string{"indoor": {"-i"}, "outdoor": {"-o"}}
	d.Vendor.Apply = []string{"sudo", "drmap", "apply", "{path}"}
	d.Vendor.Import = []string{"sudo", "drmap", "unpack", "-n", "{path}"}
	d.Vendor.Export = []string{"echo", "packed", "{path}"}
	d.Vendor.RequiresRoot = true
	return d
}

// asRoot stands in for the commands the helper runs.
type asRoot struct {
	mu  sync.Mutex
	ran [][]string
	do  func(argv []string, out io.Writer) error
}

func (r *asRoot) exec(argv []string, out io.Writer) error {
	r.mu.Lock()
	r.ran = append(r.ran, argv)
	r.mu.Unlock()
	if r.do != nil {
		return r.do(argv, out)
	}
	return nil
}

func (r *asRoot) commands() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ran
}

// serveHelper starts a helper for d and returns its socket and work directory.
func serveHelper(t *testing.T, d *Declaration, exec func([]string, io.Writer) error) (string, string) {
	t.Helper()
	socket, work := filepath.Join(t.TempDir(), "helper.sock"), t.TempDir()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	h := &Helper{Decl: d, WorkDir: work, exec: exec}
	go h.Serve(l, time.Minute)
	return socket, work
}

// ask sends one request as any caller on the socket could, not only
// HelperRunner, and returns the command's output and the helper's error.
func ask(t *testing.T, socket string, req helperRequest, upload []byte) (string, string) {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		t.Fatal(err)
	}
	conn.Write(upload)
	// Nothing more is coming, as when a caller dies part-way.
	conn.(*net.UnixConn).CloseWrite()
	var out bytes.Buffer
	replies := json.NewDecoder(conn)
	for {
		var reply helperReply
		if err := replies.Decode(&reply); err != nil {
			t.Fatalf("the helper gave no result: %v", err)
		}
		out.Write(reply.Out)
		if reply.Done {
			return out.String(), reply.Error
		}
	}
}

type packed struct {
	name, body string
	link       bool
}

// zipOf writes an archive holding entries and returns its bytes.
func zipOf(t *testing.T, entries ...packed) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		header := &zip.FileHeader{Name: e.name, Method: zip.Store}
		if e.link {
			header.SetMode(os.ModeSymlink | 0o777)
		}
		f, err := w.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, e.body)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestHelperRunsTheDeclaredCommandWithoutSudo(t *testing.T) {
	store := buildStore(t, []string{"a"}, "a", true)
	d := rootDecl(store)
	root := &asRoot{do: func(argv []string, out io.Writer) error {
		io.WriteString(out, "mapping started\n")
		return nil
	}}
	socket, _ := serveHelper(t, d, root.exec)

	var out bytes.Buffer
	if err := HelperRunner(d, socket, &out)(VerbStart, Values{Name: "hall", Env: "outdoor"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	want := []string{"drmap", "mapping", "-s", "-n", "hall", "-b", "-o"}
	if ran := root.commands(); len(ran) != 1 || !equal(ran[0], want) {
		t.Errorf("the helper ran %v, want %v", ran, want)
	}
	if out.String() != "mapping started\n" {
		t.Errorf("output = %q, want the command's", out.String())
	}
}

func TestHelperPassesOnACommandsFailure(t *testing.T) {
	store := buildStore(t, []string{"a"}, "a", true)
	d := rootDecl(store)
	// The real thing, a process: both streams reach the caller, and so does
	// how it ended.
	d.Vendor.Stop = []string{"sudo", "sh", "-c", "echo stopping; echo no mapper >&2; exit 3"}
	socket, _ := serveHelper(t, d, execute)

	var out bytes.Buffer
	err := HelperRunner(d, socket, &out)(VerbStop, Values{Name: "hall"})
	if err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("err = %v, want the command's exit status", err)
	}
	if out.String() != "stopping\nno mapper\n" {
		t.Errorf("output = %q, want both streams", out.String())
	}
}

func TestHelperDoesNotWaitForWhatACommandLeavesBehind(t *testing.T) {
	store := buildStore(t, []string{"a"}, "a", true)
	d := rootDecl(store)
	// A vendor script that starts something in the background keeps the
	// command's output open after the command itself is done.
	d.Vendor.Stop = []string{"sudo", "sh", "-c", "sleep 6 & echo stopped"}
	socket, _ := serveHelper(t, d, execute)

	var out bytes.Buffer
	began := time.Now()
	if err := HelperRunner(d, socket, &out)(VerbStop, Values{}); err != nil {
		t.Errorf("stop: %v, want the command's own success", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the helper waited %s for the background process", took)
	}
	if out.String() != "stopped\n" {
		t.Errorf("output = %q", out.String())
	}
}

func TestHelperFindsTheMapItself(t *testing.T) {
	store := buildStore(t, []string{"a", "b"}, "a", true)
	d := rootDecl(store)
	root := &asRoot{}
	socket, _ := serveHelper(t, d, root.exec)

	// The path a caller holds is never sent, so it cannot steer the command.
	if err := HelperRunner(d, socket, io.Discard)(VerbApply, Values{Name: "b", Path: "/etc"}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	want := []string{"drmap", "apply", filepath.Join(store, "b")}
	if ran := root.commands(); len(ran) != 1 || !equal(ran[0], want) {
		t.Errorf("the helper ran %v, want %v", ran, want)
	}
}

func TestHelperDeletesAMapWithoutAVendorCommand(t *testing.T) {
	store := buildStore(t, []string{"a", "b"}, "a", true)
	d := rootDecl(store)
	root := &asRoot{}
	socket, _ := serveHelper(t, d, root.exec)

	if _, problem := ask(t, socket, helperRequest{Verb: VerbRemove, Name: "b"}, nil); problem != "" {
		t.Fatalf("remove: %s", problem)
	}
	want := []string{"rm", "-rf", "--", filepath.Join(store, "b")}
	if ran := root.commands(); len(ran) != 1 || !equal(ran[0], want) {
		t.Errorf("the helper ran %v, want %v", ran, want)
	}
}

func TestHelperRefusesWhatItWasNotInstalledFor(t *testing.T) {
	store := buildStore(t, []string{"a", "b"}, "a", true)
	os.Symlink("/etc", filepath.Join(store, "linked"))
	os.Mkdir(filepath.Join(store, "two words"), 0o755)
	d := rootDecl(store)
	d.Vendor.AfterApply = []string{"systemctl", "--user", "restart", "localization"}
	root := &asRoot{}
	socket, _ := serveHelper(t, d, root.exec)

	for _, c := range []struct {
		why  string
		req  helperRequest
		want string
	}{
		{"a command that is not one of the declaration's",
			helperRequest{Verb: "shell", Name: "a"}, `does not run "shell"`},
		{"export, which is not served",
			helperRequest{Verb: VerbExport, Name: "a"}, `does not run "export"`},
		{"a command the plugin runs as the user",
			helperRequest{Verb: VerbAfterApply, Name: "b"}, "does not run as root"},
		{"a name that reads as an option",
			helperRequest{Verb: VerbStart, Name: "-rf"}, "map name"},
		{"a name that reads as a path",
			helperRequest{Verb: VerbStart, Name: "../hall"}, "map name"},
		{"an environment the plugin does not declare",
			helperRequest{Verb: VerbStart, Name: "hall", Env: "garden"}, `no "garden" setting`},
		{"a path in place of a map",
			helperRequest{Verb: VerbApply, Name: "../../etc"}, "map name"},
		{"a map that is not in the store",
			helperRequest{Verb: VerbApply, Name: "missing"}, "missing"},
		{"a map that is a link to somewhere else",
			helperRequest{Verb: VerbApply, Name: "linked"}, "not a directory of its own"},
		{"a map whose name a vendor script would split",
			helperRequest{Verb: VerbRemove, Name: "two words"}, "map name"},
		{"the active link itself",
			helperRequest{Verb: VerbRemove, Name: "active"}, "active"},
		{"deleting the active map",
			helperRequest{Verb: VerbRemove, Name: "a"}, "active"},
	} {
		_, problem := ask(t, socket, c.req, nil)
		if problem == "" || !strings.Contains(problem, c.want) {
			t.Errorf("%s: got %q, want a refusal mentioning %q", c.why, problem, c.want)
		}
	}
	if ran := root.commands(); len(ran) != 0 {
		t.Errorf("nothing should have run, got %v", ran)
	}
}

func TestHelperRefusesARequestThatIsNotOne(t *testing.T) {
	store := buildStore(t, []string{"a"}, "a", true)
	root := &asRoot{}
	socket, _ := serveHelper(t, rootDecl(store), root.exec)

	for _, raw := range []string{"not json\n", `{"verb":"start","name":"` + strings.Repeat("x", 8192) + "\"}\n"} {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(conn, raw)
		var reply helperReply
		if err := json.NewDecoder(conn).Decode(&reply); err != nil || !reply.Done || reply.Error == "" {
			t.Errorf("for %.20q: reply %+v, err %v, want a refusal", raw, reply, err)
		}
		conn.Close()
	}
	if ran := root.commands(); len(ran) != 0 {
		t.Errorf("nothing should have run, got %v", ran)
	}
}

func TestHelperImportsAnArchiveItHasChecked(t *testing.T) {
	store := buildStore(t, []string{"a"}, "a", true)
	d := rootDecl(store)
	body := zipOf(t, packed{name: "yard-20261201-100000/"},
		packed{name: "yard-20261201-100000/occ_grid.yaml", body: "image: x\n"})
	archive := filepath.Join(t.TempDir(), "yard-20261201-100000.zip")
	os.WriteFile(archive, body, 0o644)

	var handed []byte
	root := &asRoot{do: func(argv []string, out io.Writer) error {
		// What the vendor's tool is given is the helper's own copy.
		handed, _ = os.ReadFile(argv[len(argv)-1])
		return nil
	}}
	socket, work := serveHelper(t, d, root.exec)

	if err := HelperRunner(d, socket, io.Discard)(VerbImport, Values{Path: archive}); err != nil {
		t.Fatalf("import: %v", err)
	}
	ran := root.commands()
	if len(ran) != 1 || !equal(ran[0][:3], []string{"drmap", "unpack", "-n"}) {
		t.Fatalf("the helper ran %v", ran)
	}
	copied := ran[0][3]
	if filepath.Base(copied) != "yard-20261201-100000.zip" || !strings.HasPrefix(copied, work+string(filepath.Separator)) {
		t.Errorf("the tool was given %q, want the archive under its own name in %s", copied, work)
	}
	if !bytes.Equal(handed, body) {
		t.Error("the tool was not given the archive that was sent")
	}
	if left, _ := os.ReadDir(work); len(left) != 0 {
		t.Errorf("the helper left %d entries in its work directory", len(left))
	}
}

func TestHelperRefusesAnArchiveItCannotVouchFor(t *testing.T) {
	store := buildStore(t, []string{"a", "b"}, "a", true)
	root := &asRoot{}
	socket, work := serveHelper(t, rootDecl(store), root.exec)

	good := zipOf(t, packed{name: "yard/occ_grid.yaml", body: "image: x\n"})
	for _, c := range []struct {
		why, archive string
		body         []byte
		want         string
	}{
		{"not a zip by name", "yard.tar", good, ".zip archives"},
		{"a name that reads as a path", "../yard.zip", good, "map name"},
		{"a name a vendor script would split", "my yard.zip", good, "map name"},
		{"a map of that name is already there", "b.zip", zipOf(t, packed{name: "b/x"}), "already in the store"},
		{"the name of the active link", "active.zip", zipOf(t, packed{name: "active/x"}), "already in the store"},
		{"not a zip by content", "yard.zip", []byte("not a zip"), "not a zip file"},
		{"empty", "yard.zip", zipOf(t), "empty"},
		{"a file for another map", "yard.zip",
			zipOf(t, packed{name: "yard/x"}, packed{name: "a/occ_grid.yaml"}), "outside the map directory"},
		{"a file that climbs out", "yard.zip", zipOf(t, packed{name: "yard/../../etc/cron.d/x"}), "outside the map directory"},
		{"a file in place of the map", "yard.zip", zipOf(t, packed{name: "yard"}), "outside the map directory"},
		{"an absolute path", "yard.zip", zipOf(t, packed{name: "/etc/cron.d/x"}), "outside the map directory"},
		{"a link", "yard.zip", zipOf(t, packed{name: "yard/loc", body: "/etc", link: true}), "holds a link"},
	} {
		_, problem := ask(t, socket,
			helperRequest{Verb: VerbImport, Archive: c.archive, Size: int64(len(c.body))}, c.body)
		if problem == "" || !strings.Contains(problem, c.want) {
			t.Errorf("%s: got %q, want a refusal mentioning %q", c.why, problem, c.want)
		}
	}
	// Cut short on the way.
	_, problem := ask(t, socket, helperRequest{Verb: VerbImport, Archive: "yard.zip", Size: int64(len(good)) + 10}, good[:len(good)-1])
	if !strings.Contains(problem, "did not arrive whole") {
		t.Errorf("a cut-off archive: got %q", problem)
	}

	if ran := root.commands(); len(ran) != 0 {
		t.Errorf("nothing should have run, got %v", ran)
	}
	if left, _ := os.ReadDir(work); len(left) != 0 {
		t.Errorf("the helper left %d entries in its work directory", len(left))
	}
}

func TestArchiveMapNamesTheOneMapAnArchiveHolds(t *testing.T) {
	write := func(body []byte) string {
		path := filepath.Join(t.TempDir(), "upload.zip")
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// As the vendor's tool packs a map: nested, with the directory's own entry.
	name, err := ArchiveMap(write(zipOf(t, packed{name: "yard-20261201-100000/"},
		packed{name: "yard-20261201-100000/occ_grid.yaml"}, packed{name: "yard-20261201-100000/.sessions/1/x"})))
	if err != nil || name != "yard-20261201-100000" {
		t.Fatalf("ArchiveMap = %q, %v", name, err)
	}
	for why, body := range map[string][]byte{
		"not a zip":             []byte("not a zip"),
		"empty":                 zipOf(t),
		"two maps":              zipOf(t, packed{name: "yard/x"}, packed{name: "field/x"}),
		"a file that climbs":    zipOf(t, packed{name: "yard/../../etc/cron.d/x"}),
		"an absolute path":      zipOf(t, packed{name: "/etc/cron.d/x"}),
		"a link":                zipOf(t, packed{name: "yard/loc", body: "/etc", link: true}),
		"a name that is no map": zipOf(t, packed{name: "my yard/x"}),
		"files at the top":      zipOf(t, packed{name: "occ_grid.yaml"}, packed{name: "occ_grid.pgm"}),
		"one file at the top":   zipOf(t, packed{name: "occ_grid.yaml"}),
	} {
		var refused *ErrNotAMapArchive
		if name, err := ArchiveMap(write(body)); !errors.As(err, &refused) {
			t.Errorf("%s: ArchiveMap = %q, %v, want it refused", why, name, err)
		}
	}
}

func TestHelperRunnerHearsARefusalOfALargeArchive(t *testing.T) {
	// The archive is refused by its name, before any of it is read. The
	// caller is still sending it, and has to get the reason all the same.
	store := buildStore(t, []string{"a", "b"}, "a", true)
	d := rootDecl(store)
	socket, _ := serveHelper(t, d, (&asRoot{}).exec)
	archive := filepath.Join(t.TempDir(), "b.zip")
	os.WriteFile(archive, zipOf(t, packed{name: "b/cloud.pcd", body: strings.Repeat("x", 4<<20)}), 0o644)

	err := HelperRunner(d, socket, io.Discard)(VerbImport, Values{Path: archive})
	if err == nil || !strings.Contains(err.Error(), "already in the store") {
		t.Errorf("err = %v, want the helper's reason", err)
	}
}

func TestHelperIsNotHeldUpByACallerThatStopsReading(t *testing.T) {
	store := buildStore(t, []string{"a"}, "a", true)
	defer func(d time.Duration) { helperReplyTimeout = d }(helperReplyTimeout)
	helperReplyTimeout = 50 * time.Millisecond
	finished := make(chan struct{})
	root := &asRoot{do: func(argv []string, out io.Writer) error {
		// More than a socket takes without a reader.
		for i := 0; i < 64; i++ {
			out.Write(bytes.Repeat([]byte("x"), 64<<10))
		}
		close(finished)
		return nil
	}}
	socket, _ := serveHelper(t, rootDecl(store), root.exec)

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	json.NewEncoder(conn).Encode(helperRequest{Verb: VerbStop})
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the command is still waiting for its output to be read")
	}
}

func TestHelperRunnerRunsOtherCommandsItself(t *testing.T) {
	store := buildStore(t, []string{"a"}, "a", true)
	d := rootDecl(store)
	var out bytes.Buffer
	run := HelperRunner(d, filepath.Join(t.TempDir(), "no-helper.sock"), &out)

	// Export does not escalate, so no helper is needed for it.
	if err := run(VerbExport, Values{Name: "a", Path: filepath.Join(store, "a")}); err != nil {
		t.Fatalf("export: %v", err)
	}
	if want := "packed " + filepath.Join(store, "a") + "\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	err := run(VerbStop, Values{})
	if err == nil || !strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("err = %v, want it to say the helper cannot be reached", err)
	}
}

func TestAVendorSessionThroughTheHelper(t *testing.T) {
	store := buildStore(t, []string{"a"}, "a", true)
	d := rootDecl(store)
	root := &asRoot{do: func(argv []string, out io.Writer) error {
		if argv[1] == "stop_mapping" {
			dir := filepath.Join(store, "hall-20261211-120000")
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, "occ_grid.yaml"), []byte("image: x\n"), 0o644)
		}
		return nil
	}}
	socket, _ := serveHelper(t, d, root.exec)
	run := HelperRunner(d, socket, io.Discard)

	session, err := d.StartVendor("hall", "indoor", run)
	if err != nil {
		t.Fatalf("StartVendor: %v", err)
	}
	built, err := session.Stop(context.Background())
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if built.Name != "hall-20261211-120000" || built.Grid == "" {
		t.Errorf("built = %+v", built)
	}
	// Making it active goes the same way.
	root.do = func(argv []string, out io.Writer) error {
		link := filepath.Join(store, "active")
		os.Remove(link)
		return os.Symlink(argv[len(argv)-1], link)
	}
	if err := d.Use(built.Name, run); err != nil {
		t.Fatalf("Use: %v", err)
	}
	if active, _ := d.ActiveName(); active != built.Name {
		t.Errorf("active = %q, want %q", active, built.Name)
	}
}

func TestLoadHelperTrustsOnlyAFileNobodyElseCanWrite(t *testing.T) {
	store := buildStore(t, []string{"a"}, "a", true)
	block := fmt.Sprintf(`{"kind": "vendor", "start": ["sudo", "drmap", "mapping", "-s", "-n", "{name}"],
		"stop": ["sudo", "drmap", "stop_mapping"], "store": %q, "active_link": "active", "host": "local"}`, store)
	path := filepath.Join(t.TempDir(), "mapping-helper.json")

	os.WriteFile(path, []byte(block), 0o644)
	h, err := LoadHelper(path, "")
	if err != nil {
		t.Fatalf("LoadHelper: %v", err)
	}
	if h.Decl.Store() != store || !equal(h.Decl.Vendor.Stop, []string{"sudo", "drmap", "stop_mapping"}) {
		t.Errorf("declaration = %+v", h.Decl.Vendor)
	}

	os.Chmod(path, 0o664)
	if _, err := LoadHelper(path, ""); err == nil {
		t.Error("a file its group can write was trusted")
	}
	os.Chmod(path, 0o646)
	if _, err := LoadHelper(path, ""); err == nil {
		t.Error("a file anyone can write was trusted")
	}

	os.WriteFile(path, []byte(`{"kind": "native", "store": "~/emos/maps", "active_link": "active"}`), 0o644)
	os.Chmod(path, 0o644)
	if _, err := LoadHelper(path, ""); err == nil {
		t.Error("the declaration of a robot EMOS maps itself was accepted")
	}
}

func TestHelperStopsServingWhenNobodyAsks(t *testing.T) {
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "helper.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	h := &Helper{Decl: rootDecl(t.TempDir())}
	done := make(chan error, 1)
	go func() { done <- h.Serve(l, 50*time.Millisecond) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve: %v, want a quiet exit", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the helper kept waiting")
	}
}

func TestRootCommandsAreWhatTheHelperRuns(t *testing.T) {
	want := []string{
		"drmap mapping -s -n <name> -b",
		"drmap mapping -s -n <name> -b -i",
		"drmap mapping -s -n <name> -b -o",
		"drmap stop_mapping",
		"drmap apply <path>",
		"drmap unpack -n <path>",
		"rm -rf -- <path>",
	}
	if got := rootDecl("/maps").RootCommands(); !equal(got, want) {
		t.Errorf("root commands = %q, want %q", got, want)
	}
	if got := vendorDecl("/maps").RootCommands(); len(got) != 0 {
		t.Errorf("a robot whose commands need no root lists %q", got)
	}
}

func TestHelperStateFollowsWhatIsInstalled(t *testing.T) {
	dir := t.TempDir()
	config, socket := HelperConfigPath, HelperSocket
	HelperConfigPath, HelperSocket = filepath.Join(dir, "mapping-helper.json"), filepath.Join(dir, "helper.sock")
	t.Cleanup(func() { HelperConfigPath, HelperSocket = config, socket })

	if state := vendorDecl(dir).HelperState(); state != HelperNotNeeded {
		t.Errorf("state = %q for commands that need no root, want %q", state, HelperNotNeeded)
	}

	// As a plugin declares it, with fields that are empty, null and left out.
	block := `{"kind": "vendor", "start": ["sudo", "drmap", "mapping", "-s", "-n", "{name}", "-b"],
		"stop": ["sudo", "drmap", "stop_mapping"], "environments": {"indoor": ["-i"], "outdoor": ["-o"]},
		"stop_retries": 1, "store": "/maps", "grid": "occ_grid.yaml", "apply": ["sudo", "drmap", "apply", "{path}"],
		"after_apply": [], "remove": null, "active_link": "active", "requires_root": true, "host": "local",
		"area_limit_m": 150.5}`
	var d Declaration
	if err := json.Unmarshal([]byte(block), &d); err != nil {
		t.Fatal(err)
	}
	if state := d.HelperState(); state != HelperNotInstalled {
		t.Errorf("state = %q before setup, want %q", state, HelperNotInstalled)
	}

	body, err := d.HelperConfig()
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(HelperConfigPath, body, 0o644)
	if state := d.HelperState(); state != HelperNotInstalled {
		t.Errorf("state = %q with no socket, want %q", state, HelperNotInstalled)
	}
	os.WriteFile(HelperSocket, nil, 0o600)
	if state := d.HelperState(); state != HelperReady {
		t.Errorf("state = %q after setup, want %q", state, HelperReady)
	}

	// What the helper runs is what was declared.
	h, err := LoadHelper(HelperConfigPath, "")
	if err != nil {
		t.Fatalf("LoadHelper: %v", err)
	}
	if !reflect.DeepEqual(h.Decl, &d) {
		t.Errorf("the helper loaded %+v, want %+v", h.Decl.Vendor, d.Vendor)
	}

	d.Vendor.Apply = []string{"sudo", "drmap", "apply", "-f", "{path}"}
	if state := d.HelperState(); state != HelperOutOfDate {
		t.Errorf("state = %q after the plugin changed a command, want %q", state, HelperOutOfDate)
	}
}
