package installer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/automatika-robotics/emos-cli/internal/updcheck"
)

// PixiInstallHint is the one-liner shown to users who need to install pixi.
const PixiInstallHint = "curl -fsSL https://pixi.sh/install.sh | bash"

// ResolvePixi finds the pixi binary in priority order:
//  1. PATH (works in interactive shells).
//  2. ~/.pixi/bin/pixi (the pixi installer's standard target).
//  3. /usr/local/bin/pixi (system-wide installs).
//
// Returns an absolute path, or an error listing the locations checked.
func ResolvePixi() (string, error) {
	if p, err := exec.LookPath("pixi"); err == nil {
		return p, nil
	}
	var checked []string
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".pixi", "bin", "pixi")
		checked = append(checked, p)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	checked = append(checked, "/usr/local/bin/pixi")
	if st, err := os.Stat("/usr/local/bin/pixi"); err == nil && !st.IsDir() {
		return "/usr/local/bin/pixi", nil
	}
	return "", fmt.Errorf(
		"pixi not found in PATH or %v -- install it from https://pixi.sh", checked)
}

// PixiAddArgs is the pixi add invocation for pkgs on a goarch host.
//
// On an aarch64 robot the packages are resolved for aarch64 alone, so one
// missing only on x86 cannot block the install. An x86 host still resolves both
func PixiAddArgs(manifest string, pkgs []string, goarch string) []string {
	args := []string{"add", "--manifest-path", manifest}
	if goarch == "arm64" {
		args = append(args, "--platform", "linux-aarch64")
	}
	return append(args, pkgs...)
}

// WithoutSourcedROS returns env without what a sourced ROS workspace added.
func WithoutSourcedROS(env []string) []string {
	prefixes := []string{"/opt/ros"}
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "AMENT_PREFIX_PATH="); ok {
			prefixes = append(prefixes, strings.Split(v, ":")...)
		}
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		switch name {
		case "AMENT_PREFIX_PATH", "COLCON_PREFIX_PATH", "ROS_DISTRO", "ROS_VERSION", "ROS_PYTHON_VERSION":
			continue
		case "PATH", "LD_LIBRARY_PATH", "PYTHONPATH", "CMAKE_PREFIX_PATH", "PKG_CONFIG_PATH", "GZ_CONFIG_PATH":
			if value = withoutPrefixes(value, prefixes); value == "" {
				continue
			}
			kv = name + "=" + value
		}
		out = append(out, kv)
	}
	return out
}

// withoutPrefixes drops the entries of a colon-separated list that lie under
// one of prefixes.
func withoutPrefixes(list string, prefixes []string) string {
	var kept []string
	for _, entry := range strings.Split(list, ":") {
		if entry != "" && !underAny(entry, prefixes) {
			kept = append(kept, entry)
		}
	}
	return strings.Join(kept, ":")
}

func underAny(path string, prefixes []string) bool {
	for _, prefix := range prefixes {
		prefix = strings.TrimRight(prefix, "/")
		if prefix != "" && (path == prefix || strings.HasPrefix(path, prefix+"/")) {
			return true
		}
	}
	return false
}

// RunPixi runs pixi with args in the workspace at projectDir, with the output on
// the terminal.
func RunPixi(projectDir string, env []string, args ...string) error {
	pixiBin, err := ResolvePixi()
	if err != nil {
		return err
	}
	cmd := exec.Command(pixiBin, args...)
	cmd.Dir = projectDir
	cmd.Env = WithoutSourcedROS(env)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		step := args[0]
		if step == "run" {
			step += " " + args[1]
		}
		return fmt.Errorf("pixi %s failed: %w", step, err)
	}
	return nil
}

// PixiOutput runs a shell line in the workspace's environment and returns what
// it printed.
func PixiOutput(projectDir, shell string) (string, error) {
	pixiBin, err := ResolvePixi()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(pixiBin, "run", "bash", "-c", shell)
	cmd.Dir = projectDir
	cmd.Env = WithoutSourcedROS(os.Environ())
	out, err := cmd.Output()
	return string(out), err
}

// mappingBackendTask is the pixi task that builds the native mapping backend.
const mappingBackendTask = "install-mapping-backend"

// MappingBackendROSPackages are the ROS packages the backend needs that are not
// in a stock EMOS environment, named without the "ros-<distro>-" prefix.
var MappingBackendROSPackages = []string{
	"image-transport",
}

// InstallMappingBackend builds the native mapping backend into the pixi
// workspace at projectDir, with the output on the terminal.
func InstallMappingBackend(projectDir, rosDistro string, env []string) error {
	pkgs := make([]string, len(MappingBackendROSPackages))
	for i, name := range MappingBackendROSPackages {
		pkgs[i] = "ros-" + rosDistro + "-" + name
	}
	add := PixiAddArgs(filepath.Join(projectDir, "pixi.toml"), pkgs, runtime.GOARCH)
	if err := RunPixi(projectDir, env, add...); err != nil {
		return err
	}
	return RunPixi(projectDir, env, "run", mappingBackendTask)
}

// cudaPackagesTask is the pixi task that builds CUDAPackages into cudaWheelsDir.
const cudaPackagesTask = "install-cuda-packages"

// cudaWheelsDir holds the CUDA wheels in the pixi workspace. pixi installs them
// from there, so they have to stay.
const cudaWheelsDir = "cuda_wheels"

// CUDAPackages are the PyPI packages EMOS rebuilds from source to use CUDA.
var CUDAPackages = []string{"sherpa-onnx", "llama-cpp-python"}

// cudaWheelSpecs returns "<package> @ file://<wheel>" for each of CUDAPackages,
// from the wheels the build left.
func cudaWheelSpecs(projectDir string) ([]string, error) {
	built, err := filepath.Glob(filepath.Join(projectDir, cudaWheelsDir, "*.whl"))
	if err != nil {
		return nil, err
	}
	wheels := map[string]string{}
	for _, wheel := range built {
		// <distribution>-<version>-...whl, with the package's dashes as underscores
		dist, _, _ := strings.Cut(filepath.Base(wheel), "-")
		wheels[strings.ReplaceAll(dist, "_", "-")] = wheel
	}
	specs := make([]string, len(CUDAPackages))
	for i, pkg := range CUDAPackages {
		if wheels[pkg] == "" {
			return nil, fmt.Errorf("the build left no wheel for %s in %s", pkg, filepath.Join(projectDir, cudaWheelsDir))
		}
		specs[i] = pkg + " @ file://" + wheels[pkg]
	}
	return specs, nil
}

// HasCUDAPackages reports whether the manifest of the workspace at projectDir
// names the CUDA wheels.
func HasCUDAPackages(projectDir string) bool {
	manifest, err := os.ReadFile(filepath.Join(projectDir, "pixi.toml"))
	return err == nil && strings.Contains(string(manifest), "/"+cudaWheelsDir+"/")
}

// InstallCUDAPackages builds CUDAPackages with the CUDA toolkit at cudaRoot in
// the pixi workspace at projectDir, with the output on the terminal, and hands
// the wheels to pixi.
func InstallCUDAPackages(projectDir, cudaRoot string, env []string) error {
	env = append(env, "EMOS_CUDA="+cudaRoot)
	if err := RunPixi(projectDir, env, "run", cudaPackagesTask); err != nil {
		return err
	}
	specs, err := cudaWheelSpecs(projectDir)
	if err != nil {
		return err
	}
	return RunPixi(projectDir, env, cudaPackagesArgs("add", specs, runtime.GOARCH)...)
}

// SetAsideCUDAPackages puts the workspace at projectDir back on the
// repository's packages and keeps the wheels. An update does this before it
// pulls, and RestoreCUDAPackages after it.
func SetAsideCUDAPackages(projectDir string, env []string) error {
	// pixi remove fails on entries the manifest does not have
	if !HasCUDAPackages(projectDir) {
		return nil
	}
	return RunPixi(projectDir, env, cudaPackagesArgs("remove", CUDAPackages, runtime.GOARCH)...)
}

// RemoveCUDAPackages puts the workspace at projectDir back on the repository's
// packages, and forgets the wheels.
func RemoveCUDAPackages(projectDir string, env []string) error {
	if err := SetAsideCUDAPackages(projectDir, env); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(projectDir, cudaWheelsDir))
}

// KeptCUDAWheels reports whether the workspace at projectDir holds a wheel for
// each of CUDAPackages.
func KeptCUDAWheels(projectDir string) bool {
	_, err := cudaWheelSpecs(projectDir)
	return err == nil
}

// cudaProbe checks, in the workspace's environment, that the packages named
// after it load, satisfy the versions the manifest asks for and still offload
// to the GPU.
const cudaProbe = `python3 -c '
import sys, tomllib, importlib.metadata as metadata
from packaging.specifiers import SpecifierSet
import sherpa_onnx, llama_cpp

def no(why):
    print(why)
    sys.exit(1)

wanted = tomllib.load(open("pixi.toml", "rb")).get("pypi-dependencies", {})
for name in sys.argv[1:]:
    spec = wanted.get(name, "*")
    if isinstance(spec, dict):
        spec = spec.get("version", "*")
    version = metadata.version(name).split("+")[0]
    if spec != "*" and not SpecifierSet(spec).contains(version, prereleases=True):
        no(f"{name} {version} does not satisfy {spec}")
if not llama_cpp.llama_supports_gpu_offload():
    no("llama-cpp-python does not use the GPU")
'`

// RestoreCUDAPackages hands the wheels an update kept back to pixi and checks
// them there.
func RestoreCUDAPackages(projectDir string, env []string) error {
	specs, err := cudaWheelSpecs(projectDir)
	if err != nil {
		return err
	}
	if err := RunPixi(projectDir, env, cudaPackagesArgs("add", specs, runtime.GOARCH)...); err != nil {
		return err
	}
	out, err := PixiOutput(projectDir, cudaProbe+" "+strings.Join(CUDAPackages, " "))
	if err == nil {
		return nil
	}
	if reason := lastLine(out); reason != "" {
		return errors.New(reason)
	}
	return errors.New("they no longer load")
}

// cudaPackagesArgs is the pixi add or remove of PyPI pkgs for the platform of a
// goarch host alone.
func cudaPackagesArgs(verb string, pkgs []string, goarch string) []string {
	platform := "linux-64"
	if goarch == "arm64" {
		platform = "linux-aarch64"
	}
	return append([]string{verb, "--pypi", "--platform", platform}, pkgs...)
}

// machineCUDAPlatform is the pixi platform the CLI declares for the CUDA version
// of the machine it runs on.
const machineCUDAPlatform = "emos-cuda"

// machineCUDAMinPixi is the oldest pixi the platform commands were checked on.
const machineCUDAMinPixi = "0.80.0"

// jetsonRelease is a file NVIDIA's Jetson system images carry.
var jetsonRelease = "/etc/nv_tegra_release"

// pixiMachine is what pixi info reports about the machine.
type pixiMachine struct {
	Version         string   `json:"version"`
	Subdir          string   `json:"platform"`
	VirtualPackages []string `json:"virtual_packages"`
}

// cuda returns the CUDA version pixi found, or "" when it found none.
func (m pixiMachine) cuda() string {
	for _, pkg := range m.VirtualPackages {
		if spec, ok := strings.CutPrefix(pkg, "__cuda="); ok {
			version, _, _ := strings.Cut(spec, "=")
			return version
		}
	}
	return ""
}

// SetMachineCUDA declares machineCUDAPlatform in the workspace at projectDir for
// the CUDA version pixi finds on this machine, and returns a line on what it
// did.
func SetMachineCUDA(projectDir string, env []string) (string, error) {
	pixiBin, err := ResolvePixi()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(pixiBin, "info", "--json")
	cmd.Dir = projectDir
	cmd.Env = WithoutSourcedROS(env)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("pixi info failed: %w", err)
	}
	var machine pixiMachine
	if err := json.Unmarshal(out, &machine); err != nil {
		return "", fmt.Errorf("pixi info: %w", err)
	}
	cuda := machine.cuda()
	if cuda == "" {
		return "", nil
	}
	if updcheck.IsNewer(machine.Version, machineCUDAMinPixi) {
		return fmt.Sprintf("pixi %s cannot pick the packages for this machine's CUDA %s. "+
			"Update it with 'pixi self-update', then run 'emos update'.", machine.Version, cuda), nil
	}
	_, err = os.Stat(jetsonRelease)
	for _, args := range machineCUDAArgs(machine.Subdir, cuda, err == nil) {
		if err := RunPixi(projectDir, env, args...); err != nil {
			return "", err
		}
	}
	return "The packages are picked for this machine's CUDA " + cuda + ".", nil
}

// machineCUDAArgs are the pixi invocations that declare machineCUDAPlatform for
// CUDA version cuda on the conda subdir, ahead of the plain platform.
func machineCUDAArgs(subdir, cuda string, jetson bool) [][]string {
	calls := [][]string{
		{"workspace", "platform", "add", "--no-install", "--cuda", cuda, machineCUDAPlatform + "=" + subdir},
		{"workspace", "platform", "move", "--no-install", "--to-top", machineCUDAPlatform},
	}
	// NOTE: conda-forge builds CUDA 12 for Jetsons as a variant of its own.
	// From CUDA 13 on a Jetson takes the default one.
	if jetson && strings.HasPrefix(cuda, "12.") {
		calls = append(calls, []string{"add", "--no-install", "--platform", machineCUDAPlatform, "arm-variant=*=tegra"})
	}
	return calls
}

// machineCUDAEntry matches machineCUDAPlatform in the manifest's platforms list.
var machineCUDAEntry = regexp.MustCompile(
	`\{[^{}]*"` + machineCUDAPlatform + `"[^{}]*\},\s*|,\s*\{[^{}]*"` + machineCUDAPlatform + `"[^{}]*\}`)

// ClearMachineCUDA takes machineCUDAPlatform out of the manifest of the
// workspace at projectDir.
func ClearMachineCUDA(projectDir string) error {
	path := filepath.Join(projectDir, "pixi.toml")
	manifest, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	cleared := withoutMachineCUDA(string(manifest))
	if cleared == string(manifest) {
		return nil
	}
	return os.WriteFile(path, []byte(cleared), 0o644)
}

// withoutMachineCUDA returns manifest without machineCUDAPlatform and the
// tables pixi wrote for it.
func withoutMachineCUDA(manifest string) string {
	var kept []string
	inTable := false
	for _, line := range strings.SplitAfter(manifest, "\n") {
		if strings.HasPrefix(line, "[target."+machineCUDAPlatform+".") {
			inTable = true
			// pixi put an empty line ahead of the table
			if n := len(kept); n > 0 && strings.TrimSpace(kept[n-1]) == "" {
				kept = kept[:n-1]
			}
			continue
		}
		if inTable && strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "[") {
			continue
		}
		inTable = false
		if strings.HasPrefix(line, "platforms") {
			line = machineCUDAEntry.ReplaceAllString(line, "")
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "")
}
