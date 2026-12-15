package mapping

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The helper runs the commands of a vendor declaration that need root, for a
// caller that cannot escalate like the dashboard that cant use sudo.
// systemd starts it as root on a socket only that caller's user may open.
//
// A request names a command and a map.

// Where 'emos map setup' installs the helper
var (
	HelperConfigPath = "/etc/emos/mapping-helper.json"
	HelperSocket     = "/run/emos/mapping-helper.sock"
)

// HelperIdle is how long the helper waits for a request before it exits.
// systemd starts it again on the next one.
const HelperIdle = 30 * time.Second

var (
	// helperRequestTimeout is how long a caller has to send its request.
	helperRequestTimeout = 10 * time.Second
	// helperCommandTimeout bounds one command, and the upload of an archive.
	helperCommandTimeout = 10 * time.Minute
	// helperReplyTimeout is how long a caller may leave output unread.
	helperReplyTimeout = 5 * time.Second
)

// helperRequest asks for one command. The archive of an import follows the
// request line, Size bytes of it.
type helperRequest struct {
	Verb    Verb   `json:"verb"`
	Name    string `json:"name,omitempty"`
	Env     string `json:"env,omitempty"`
	Archive string `json:"archive,omitempty"`
	Size    int64  `json:"size,omitempty"`
}

// helperReply is one line back. A piece of the command's output, or the result
// that ends the exchange.
type helperReply struct {
	Out   []byte `json:"out,omitempty"`
	Done  bool   `json:"done,omitempty"`
	Error string `json:"error,omitempty"`
}

// Helper serves the root commands of one vendor declaration.
type Helper struct {
	// Decl is the declaration the helper was installed with.
	Decl *Declaration
	// WorkDir holds an archive while it is checked and imported. Empty uses
	// the system's temporary directory.
	WorkDir string
	// exec runs a command with its output going to out.
	exec func(argv []string, out io.Writer) error
}

// RootCommands are the commands the helper would run for this declaration, as
// an operator reads them. Empty when none of them needs root.
func (d *Declaration) RootCommands() []string {
	var lines []string
	for _, verb := range []Verb{VerbStart, VerbStop, VerbApply, VerbAfterApply, VerbImport, VerbRemove} {
		envs := []string{""}
		if verb == VerbStart {
			envs = append(envs, d.EnvironmentChoices()...)
		}
		for _, env := range envs {
			argv, err := d.Command(verb, Values{Name: "<name>", Path: "<path>", Env: env})
			if err == nil && Escalates(argv) && len(argv) > 1 {
				lines = append(lines, strings.Join(argv[1:], " "))
			}
		}
	}
	return lines
}

// HelperConfig is the file the helper is installed with, the declaration as
// LoadHelper reads it.
func (d *Declaration) HelperConfig() ([]byte, error) {
	return json.MarshalIndent(struct {
		Kind Kind `json:"kind"`
		*Vendor
	}{d.Kind, d.Vendor}, "", "  ")
}

// HelperState is whether the helper can run a declaration's root commands.
type HelperState string

const (
	// HelperNotNeeded is a robot none of whose commands needs root.
	HelperNotNeeded HelperState = "not_needed"
	// HelperNotInstalled is before 'emos map setup'.
	HelperNotInstalled HelperState = "not_installed"
	// HelperOutOfDate is a helper installed for another declaration than the
	// plugin's current one. It runs the commands it was installed with.
	HelperOutOfDate HelperState = "out_of_date"
	HelperReady     HelperState = "ready"
)

// HelperState reports whether the installed helper serves this declaration.
func (d *Declaration) HelperState() HelperState {
	if len(d.RootCommands()) == 0 {
		return HelperNotNeeded
	}
	data, err := os.ReadFile(HelperConfigPath)
	if err != nil {
		return HelperNotInstalled
	}
	if _, err := os.Stat(HelperSocket); err != nil {
		return HelperNotInstalled
	}
	var installed Declaration
	if json.Unmarshal(data, &installed) != nil || !reflect.DeepEqual(&installed, d) {
		return HelperOutOfDate
	}
	return HelperReady
}

// LoadHelper reads the declaration the helper was installed with. That file
// decides what runs as root, so one somebody else could have written is
// refused.
func LoadHelper(path, workDir string) (*Helper, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() || info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%s must belong to the helper's user, and nobody else may write to it", path)
	}
	var decl Declaration
	if err := json.NewDecoder(f).Decode(&decl); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if decl.Kind != KindVendor {
		return nil, fmt.Errorf("%s is not the declaration of a robot that maps with its own software", path)
	}
	return &Helper{Decl: &decl, WorkDir: workDir, exec: execute}, nil
}

// ActivationListener returns the socket systemd started this process on.
func ActivationListener() (*net.UnixListener, error) {
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		return nil, errors.New("the mapping helper is started by systemd on its socket")
	}
	passed := os.NewFile(3, "socket")
	defer passed.Close()
	l, err := net.FileListener(passed)
	if err != nil {
		return nil, err
	}
	unix, ok := l.(*net.UnixListener)
	if !ok {
		return nil, errors.New("the mapping helper needs a unix socket")
	}
	return unix, nil
}

// Serve answers requests on l, one at a time, until none has come for idle.
func (h *Helper) Serve(l *net.UnixListener, idle time.Duration) error {
	for {
		l.SetDeadline(time.Now().Add(idle))
		conn, err := l.Accept()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil
		}
		if err != nil {
			return err
		}
		h.handle(conn)
	}
}

// handle answers one request.
func (h *Helper) handle(conn net.Conn) {
	defer conn.Close()
	out := &replyWriter{conn: conn, enc: json.NewEncoder(conn)}

	var req helperRequest
	conn.SetReadDeadline(time.Now().Add(helperRequestTimeout))
	in := bufio.NewReader(conn)
	line, long, err := in.ReadLine()
	if err == nil && long {
		err = errors.New("the request is too long")
	}
	if err == nil {
		err = json.Unmarshal(line, &req)
	}
	if err == nil {
		conn.SetReadDeadline(time.Now().Add(helperCommandTimeout))
		upload := &io.LimitedReader{R: in, N: req.Size}
		err = h.run(&req, upload, out)
		// A caller sends its whole archive before it reads the answer.
		io.Copy(io.Discard, upload)
	}

	reply, result := helperReply{Done: true}, "done"
	if err != nil {
		reply.Error, result = err.Error(), err.Error()
	}
	out.send(reply)
	log.Printf("mapping helper: %q %q %q: %s", req.Verb, req.Name, req.Archive, result)
}

// run checks a request and runs its command.
func (h *Helper) run(req *helperRequest, upload io.Reader, out io.Writer) error {
	values, cleanup, err := h.values(req, upload)
	if err != nil {
		return err
	}
	defer cleanup()
	argv, err := h.Decl.Command(req.Verb, values)
	if err != nil {
		return err
	}
	if !Escalates(argv) || len(argv) < 2 {
		return fmt.Errorf("this robot's %s command does not run as root", req.Verb)
	}
	// The helper is what sudo would have made of the caller.
	return h.exec(argv[1:], out)
}

// values checks a request and returns what its command runs with.
func (h *Helper) values(req *helperRequest, upload io.Reader) (Values, func(), error) {
	none := func() {}
	switch req.Verb {
	case VerbStart:
		return Values{Name: req.Name, Env: req.Env}, none, CheckName(req.Name)
	case VerbStop:
		if req.Name == "" {
			return Values{}, none, nil
		}
		return Values{Name: req.Name}, none, CheckName(req.Name)
	case VerbApply, VerbAfterApply, VerbRemove:
		m, err := h.storedMap(req.Name)
		if err != nil {
			return Values{}, none, err
		}
		if req.Verb == VerbRemove && m.Active {
			return Values{}, none, &ErrMapIsActive{Name: m.Name}
		}
		return mapValues(m), none, nil
	case VerbImport:
		path, cleanup, err := h.receive(req, upload)
		return Values{Path: path}, cleanup, err
	}
	return Values{}, none, fmt.Errorf("the mapping helper does not run %q", req.Verb)
}

// storedMap finds a map in the store. Its name goes to a vendor tool as root,
// so one CheckName would refuse is refused here too.
func (h *Helper) storedMap(name string) (*Map, error) {
	if err := CheckName(name); err != nil {
		return nil, err
	}
	m, err := h.Decl.Find(name)
	if err != nil {
		return nil, err
	}
	if info, err := os.Lstat(m.Path); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("map %q is not a directory of its own in the store", name)
	}
	return m, nil
}

// receive takes the archive of an import into the helper's own directory and
// checks it there, so what the vendor's tool unpacks as root is what was
// checked. The returned func removes it.
func (h *Helper) receive(req *helperRequest, upload io.Reader) (string, func(), error) {
	none := func() {}
	name := strings.TrimSuffix(req.Archive, ".zip")
	if name == req.Archive {
		return "", none, fmt.Errorf("the mapping helper imports .zip archives, not %q", req.Archive)
	}
	if err := CheckName(name); err != nil {
		return "", none, err
	}
	// The vendor's tool replaces a map of the archive's name.
	var missing *ErrNoSuchMap
	if _, err := h.Decl.Find(name); err == nil || name == h.Decl.activeLink() {
		return "", none, fmt.Errorf("a map named %q is already in the store", name)
	} else if !errors.As(err, &missing) {
		return "", none, err
	}

	dir, err := os.MkdirTemp(h.WorkDir, "import-")
	if err != nil {
		return "", none, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	path := filepath.Join(dir, req.Archive)
	if err := save(upload, path, req.Size); err != nil {
		cleanup()
		return "", none, err
	}
	if err := checkArchive(path, name); err != nil {
		cleanup()
		return "", none, err
	}
	return path, cleanup, nil
}

// save writes size bytes of r to a new file at path.
func save(r io.Reader, path string, size int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, r)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil && n != size {
		err = errors.New("the archive did not arrive whole")
	}
	return err
}

// checkArchive refuses an archive that would unpack anywhere but into one
// directory called name, or that holds a link.
func checkArchive(path, name string) error {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("the archive is not a zip file: %w", err)
	}
	defer archive.Close()
	return checkEntries(archive.File, name)
}

// checkEntries is checkArchive for an archive that is open.
func checkEntries(entries []*zip.File, name string) error {
	if len(entries) == 0 {
		return errors.New("the archive is empty")
	}
	for _, entry := range entries {
		parts := strings.Split(entry.Name, "/")
		if len(parts) < 2 || parts[0] != name || slices.Contains(parts, "..") || strings.Contains(entry.Name, `\`) {
			return fmt.Errorf("the archive holds %q, which is outside the map directory %s/", entry.Name, name)
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("the archive holds a link, %q", entry.Name)
		}
	}
	return nil
}

// ArchiveMap is the name of the map a vendor's archive holds, the directory
// its first entry is in. The rest of the archive is held to checkArchive's
// rules.
func ArchiveMap(path string) (string, error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return "", &ErrNotAMapArchive{Path: path, Reason: "it is not a zip file"}
	}
	defer archive.Close()
	name := ""
	if len(archive.File) > 0 {
		name, _, _ = strings.Cut(archive.File[0].Name, "/")
	}
	err = checkEntries(archive.File, name)
	if err == nil {
		err = CheckName(name)
	}
	if err != nil {
		return "", &ErrNotAMapArchive{Path: path, Reason: err.Error()}
	}
	return name, nil
}

// execute runs argv on this machine, its output going to out.
func execute(argv []string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), helperCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = "/"
	cmd.Stdout, cmd.Stderr = out, out
	// A vendor tool may leave a child behind that keeps the output open. The
	// tool's own result stands.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); !errors.Is(err, exec.ErrWaitDelay) {
		return err
	}
	return nil
}

// replyWriter sends a command's output to the caller as it comes. A caller
// that stops reading does not hold the command up and its output is dropped.
type replyWriter struct {
	conn net.Conn
	enc  *json.Encoder
	gone bool
}

func (w *replyWriter) Write(p []byte) (int, error) {
	w.send(helperReply{Out: p})
	return len(p), nil
}

func (w *replyWriter) send(reply helperReply) {
	if w.gone {
		return
	}
	w.conn.SetWriteDeadline(time.Now().Add(helperReplyTimeout))
	w.gone = w.enc.Encode(reply) != nil
}

// HelperRunner is the Runner of a caller that cannot escalate. A command that
// would ask for a password goes to the helper on socket. Either way the
// command's output goes to out.
func HelperRunner(d *Declaration, socket string, out io.Writer) Runner {
	return func(verb Verb, v Values) error {
		argv, err := d.Command(verb, v)
		if err != nil {
			return err
		}
		if Escalates(argv) {
			return askHelper(socket, verb, v, out)
		}
		return execute(argv, out)
	}
}

// askHelper has the helper on socket run one command.
func askHelper(socket string, verb Verb, v Values, out io.Writer) error {
	req := helperRequest{Verb: verb, Name: v.Name, Env: v.Env}
	var archive *os.File
	if verb == VerbImport {
		f, err := os.Open(v.Path)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		req = helperRequest{Verb: verb, Archive: filepath.Base(v.Path), Size: info.Size()}
		archive = f
	}

	conn, err := net.Dial("unix", socket)
	if err != nil {
		return fmt.Errorf("the mapping helper cannot be reached: %w", err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return fmt.Errorf("the mapping helper cannot be reached: %w", err)
	}
	if archive != nil {
		if _, err := io.Copy(conn, archive); err != nil {
			return fmt.Errorf("send the archive to the mapping helper: %w", err)
		}
	}

	replies := json.NewDecoder(conn)
	for {
		var reply helperReply
		if err := replies.Decode(&reply); err != nil {
			return fmt.Errorf("the mapping helper stopped answering: %w", err)
		}
		out.Write(reply.Out)
		if reply.Done {
			if reply.Error != "" {
				return errors.New(reply.Error)
			}
			return nil
		}
	}
}
