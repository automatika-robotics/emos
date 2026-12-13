package installer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// The mapping helper runs a robot's own mapping commands as root for the
// dashboard. systemd starts it on a request to its socket.
const (
	MappingHelperSocketUnit  = "emos-mapping-helper.socket"
	MappingHelperServiceUnit = "emos-mapping-helper.service"
	// MappingHelperBinary is the emos binary root runs, where the install
	// script puts it.
	MappingHelperBinary = "/usr/local/bin/emos"
	// mappingHelperCache is the helper's own directory under /var/cache.
	mappingHelperCache = "emos-mapping-helper"

	unitDir = "/etc/systemd/system/"
)

// mappingHelperRootOnly are the binary and the folders above it. Whoever can
// change one of them decides what root runs.
var mappingHelperRootOnly = []string{"/usr/local", "/usr/local/bin", MappingHelperBinary}

// MappingHelper is one installation of the helper.
type MappingHelper struct {
	// User is the only one who may open Socket.
	User   string
	Socket string
	// Config is the file holding the declaration the helper runs.
	Config string
}

// units renders the helper's socket and service units.
func (h MappingHelper) units() (socket, service string) {
	socket = "[Unit]\n" +
		"Description=EMOS mapping helper socket\n" +
		"\n[Socket]\n" +
		"ListenStream=" + h.Socket + "\n" +
		"SocketUser=" + h.User + "\n" +
		"SocketMode=0600\n" +
		// A socket nobody listens on is not left behind.
		"RemoveOnStop=true\n" +
		"\n[Install]\n" +
		"WantedBy=sockets.target\n"
	service = "[Unit]\n" +
		"Description=EMOS mapping helper\n" +
		"\n[Service]\n" +
		// Not started while the binary or a folder above it is not root's.
		"ExecCondition=/usr/bin/test -O " + strings.Join(mappingHelperRootOnly, " -a -O ") + "\n" +
		"ExecStart=" + MappingHelperBinary + " map helper\n" +
		"CacheDirectory=" + mappingHelperCache + "\n" +
		// What a vendor command leaves running outlives the helper, as it
		// would under sudo.
		"KillMode=process\n"
	return socket, service
}

// NotRootOnly lists what Install gives back to root.
func (h MappingHelper) NotRootOnly() []string {
	var paths []string
	for _, path := range mappingHelperRootOnly {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !ok || owner.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
			paths = append(paths, path)
		}
	}
	return paths
}

// Install installs the helper with the declaration it runs, and starts
// listening. Every step goes through sudo.
func (h MappingHelper) Install(declaration []byte) error {
	socket, service := h.units()
	// First stop the one that is installed
	_ = exec.Command("sudo", "systemctl", "stop", MappingHelperSocketUnit, MappingHelperServiceUnit).Run()
	_ = exec.Command("sudo", "systemctl", "reset-failed", MappingHelperSocketUnit, MappingHelperServiceUnit).Run()
	type step struct {
		argv  []string
		input string
	}
	var steps []step
	if paths := h.NotRootOnly(); len(paths) > 0 {
		steps = append(steps,
			step{argv: append([]string{"chown", "root:root"}, paths...)},
			step{argv: append([]string{"chmod", "go-w"}, paths...)})
	}
	steps = append(steps,
		step{argv: []string{"install", "-d", "-m", "0755", filepath.Dir(h.Config)}},
		step{[]string{"tee", h.Config}, string(declaration)},
		step{argv: []string{"chmod", "0644", h.Config}},
		step{[]string{"tee", unitDir + MappingHelperServiceUnit}, service},
		step{[]string{"tee", unitDir + MappingHelperSocketUnit}, socket},
		step{argv: []string{"systemctl", "daemon-reload"}},
		step{argv: []string{"systemctl", "enable", "--now", MappingHelperSocketUnit}},
	)
	for _, step := range steps {
		cmd := exec.Command("sudo", step.argv...)
		cmd.Stdin = strings.NewReader(step.input)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("sudo %s: %w", strings.Join(step.argv, " "), err)
		}
	}
	return nil
}

// Uninstall removes what Install installed.
func (h MappingHelper) Uninstall() {
	for _, argv := range [][]string{
		{"systemctl", "disable", "--now", MappingHelperSocketUnit},
		{"systemctl", "stop", MappingHelperServiceUnit},
		{"rm", "-f", unitDir + MappingHelperSocketUnit, unitDir + MappingHelperServiceUnit, h.Config},
		// Only when nothing else is in them.
		{"rmdir", filepath.Dir(h.Config), filepath.Dir(h.Socket)},
		{"rm", "-rf", "/var/cache/" + mappingHelperCache},
		{"systemctl", "daemon-reload"},
	} {
		_ = exec.Command("sudo", argv...).Run()
	}
}
