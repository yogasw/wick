package cli

import (
	"embed"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/yogasw/wick/internal/pqwrap"
)

func Execute(tpl, designSystem, installScripts embed.FS) {
	root := &cobra.Command{
		Use:   "wick",
		Short: "Scaffold agent-first Go projects",
	}
	root.AddCommand(initCmd(tpl, designSystem, installScripts))
	root.AddCommand(skillCmd(tpl, designSystem))
	root.AddCommand(devCmd())
	root.AddCommand(setupCmd())
	root.AddCommand(buildCmd())
	root.AddCommand(testCmd())
	root.AddCommand(tidyCmd())
	root.AddCommand(generateCmd())
	root.AddCommand(runCmd())
	root.AddCommand(serverCmd())
	root.AddCommand(workerCmd())
	root.AddCommand(allCmd())
	root.AddCommand(upgradeCmd())
	root.AddCommand(mcpCmd())
	root.AddCommand(doctorCmd())
	root.AddCommand(memoryCmd())
	root.AddCommand(workflowCmd())
	root.AddCommand(pluginCmd())
	root.AddCommand(pqwrap.Command())
	root.AddCommand(versionCmd())
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
