package cmd

import (
	"fmt"
	"log"
	"os"
	"os/user"

	"github.com/automatika-robotics/emos-cli/internal/config"
	"github.com/automatika-robotics/emos-cli/internal/installer"
	"github.com/automatika-robotics/emos-cli/internal/mapping"
	"github.com/automatika-robotics/emos-cli/internal/ui"
	"github.com/spf13/cobra"
)

var mapHelperConfig string

func init() {
	helperCmd := &cobra.Command{
		Use:    "helper",
		Short:  "Run the robot's own mapping commands that need root (started by systemd)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE:   runMapHelper,
	}
	helperCmd.Flags().StringVar(&mapHelperConfig, "config", mapping.HelperConfigPath,
		"the mapping declaration the helper was installed with")
	mapCmd.AddCommand(helperCmd)
}

// runMapHelper serves the mapping commands that need root to the dashboard.
// systemd starts it as root on a socket; 'emos map setup' installs both.
func runMapHelper(cmd *cobra.Command, args []string) error {
	// The journal stamps each line itself.
	log.SetFlags(0)
	socket, err := mapping.ActivationListener()
	if err != nil {
		return err
	}
	// systemd names the directory it keeps for the unit, on disk and private.
	helper, err := mapping.LoadHelper(mapHelperConfig, os.Getenv("CACHE_DIRECTORY"))
	if err != nil {
		return err
	}
	return helper.Serve(socket, mapping.HelperIdle)
}

// setUpMapHelper installs the helper for a robot that maps with its own
// software, when some of its commands need root.
func setUpMapHelper(decl *mapping.Declaration) error {
	state := decl.HelperState()
	if state == mapping.HelperNotNeeded {
		ui.Info("This robot maps with its own software, so there is nothing to set up.")
		return nil
	}
	warnIfSudo()
	if !(installer.SystemdUnit{}).IsSupported() {
		ui.Error("The mapping helper is started by systemd, which this machine does not have.")
		return fmt.Errorf("systemd not detected")
	}

	// Root runs the installed binary. One anywhere else cannot be kept from
	// its user.
	if info, err := os.Lstat(installer.MappingHelperBinary); err != nil || !info.Mode().IsRegular() {
		ui.Error("The mapping helper runs " + installer.MappingHelperBinary + ", and emos is not installed there.")
		return fmt.Errorf("emos is not installed at %s", installer.MappingHelperBinary)
	}

	// The dashboard's user, or whoever starts it by hand when it is no service.
	asker := installer.UnitUser(config.DashboardServiceName)
	if asker == "" {
		asker = os.Getenv("SUDO_USER")
	}
	if asker == "" {
		me, err := user.Current()
		if err != nil {
			return err
		}
		asker = me.Username
	}

	ui.Header("MAPPING HELPER")
	ui.Info("This robot's own mapping commands need root, and the dashboard cannot ask for a password.")
	ui.Info("A helper runs them for it. systemd starts it as root when the dashboard asks, and only the user '" +
		asker + "' can ask.")
	ui.Info("It runs these commands and no others:")
	for _, line := range decl.RootCommands() {
		ui.Faint("  " + line)
	}
	helper := installer.MappingHelper{User: asker, Socket: mapping.HelperSocket, Config: mapping.HelperConfigPath}
	if paths := helper.NotRootOnly(); len(paths) > 0 {
		ui.Info("The helper is " + installer.MappingHelperBinary + " run as root, so only root may be able to change it.")
		ui.Info("Installing gives these back to root. Changing them needs sudo afterwards:")
		for _, path := range paths {
			ui.Faint("  " + path)
		}
	}
	switch state {
	case mapping.HelperReady:
		ui.Info("It is installed and up to date. Installing it again does no harm.")
	case mapping.HelperOutOfDate:
		ui.Warn("The plugin's mapping commands have changed since the helper was installed.")
	}
	if !ui.Confirm("Install the mapping helper? (requires sudo)") {
		ui.Info("Left alone.")
		return nil
	}
	body, err := decl.HelperConfig()
	if err != nil {
		return err
	}
	if err := helper.Install(body); err != nil {
		ui.Error("The mapping helper was not installed.")
		return err
	}
	ui.Success("The dashboard can now run this robot's mapping commands.")
	return nil
}
