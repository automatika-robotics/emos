package container

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func docker(args ...string) *exec.Cmd {
	return exec.Command("docker", args...)
}

func run(args ...string) (string, error) {
	cmd := docker(args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func Exists(name string) bool {
	_, err := run("inspect", name)
	return err == nil
}

func IsRunning(name string) bool {
	out, err := run("inspect", "-f", "{{.State.Status}}", name)
	return err == nil && out == "running"
}

func Status(name string) string {
	out, err := run("inspect", "-f", "{{.State.Status}}", name)
	if err != nil {
		return "not found"
	}
	return out
}

// ImageLabel returns the value of a label on a local image, empty when the
// image or the label is absent.
func ImageLabel(image, label string) string {
	out, err := run("image", "inspect", "-f", "{{ index .Config.Labels \""+label+"\" }}", image)
	if err != nil {
		return ""
	}
	return out
}

func Start(name string) error {
	_, err := run("start", name)
	return err
}

func Stop(name string) error {
	_, err := run("stop", "-t", "2", name)
	return err
}

func Remove(name string) error {
	_, err := run("rm", "-f", name)
	return err
}

func Pull(image string) error {
	cmd := docker("pull", image)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// HasNVIDIARuntime checks if the Docker NVIDIA runtime is available.
func HasNVIDIARuntime() bool {
	out, err := run("info", "--format", "{{range $k, $v := .Runtimes}}{{$k}} {{end}}")
	if err != nil {
		return false
	}
	return strings.Contains(out, "nvidia")
}

func Run(name, image string, extraArgs ...string) error {
	// Make the recordings folder as the user, before a recipe makes it as root
	os.MkdirAll(os.Getenv("HOME")+"/emos/recordings", 0755)
	args := []string{
		"run", "-d", "-it",
		"--restart", "always",
		"--privileged",
		"-v", "/dev/bus/usb:/dev/bus/usb",
		"-v", os.Getenv("HOME") + "/emos:/emos",
		// Mount it at the home of the container too, where ~/emos is looked for
		// TODO: The previous mount can be removed after daugther packages
		// use only this location.
		"-v", os.Getenv("HOME") + "/emos:/root/emos",
		"--name", name,
		"--network", "host",
	}
	// Size /dev/shm to half the machine's memory, as it is without a container
	var machine syscall.Sysinfo_t
	if err := syscall.Sysinfo(&machine); err == nil {
		half := uint64(machine.Totalram) * uint64(machine.Unit) / 2
		args = append(args, "--shm-size", strconv.FormatUint(half, 10))
	}
	if HasNVIDIARuntime() {
		args = append(args, "--runtime", "nvidia", "--gpus=all")
	}
	args = append(args, extraArgs...)
	args = append(args, image)
	_, err := run(args...)
	return err
}

// ephemeralArgs builds the `docker run --rm` argument list shared by the
// streaming and capturing variants. The image entrypoint sources the ROS stack before execing the command.
func ephemeralArgs(image, command string) []string {
	return []string{
		"run", "--rm",
		"-v", os.Getenv("HOME") + "/emos:/emos",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-e", "HOME=/tmp",
		image,
		"bash", "-c", command,
	}
}

// RunEphemeral runs a one-off command in a throwaway container and streams its
// combined output to out.
func RunEphemeral(image, command string, out io.Writer) error {
	cmd := docker(ephemeralArgs(image, command)...)
	cmd.Stdout = out
	cmd.Stderr = out
	return cmd.Run()
}

// RunEphemeralCapture runs a one-off command in a throwaway container and
// returns its trimmed stdout (stderr is folded into the error).
func RunEphemeralCapture(image, command string) (string, error) {
	return run(ephemeralArgs(image, command)...)
}

func Exec(name, command string) (string, error) {
	return run("exec", name, "bash", "-c", command)
}

func ExecDetached(name, command string) error {
	_, err := run("exec", "-d", name, "bash", "-c", command)
	return err
}

func FileExists(name, path string) bool {
	_, err := Exec(name, fmt.Sprintf("test -f '%s'", path))
	return err == nil
}

func DirExists(name, path string) bool {
	_, err := Exec(name, fmt.Sprintf("test -d '%s'", path))
	return err == nil
}
