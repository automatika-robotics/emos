package cmd

import (
	"log"
	"os"

	"github.com/automatika-robotics/emos-cli/internal/mapping"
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
