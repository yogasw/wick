//go:build !linux

package pqwrap

import (
	"errors"

	"github.com/spf13/cobra"
)

func workspaceRegistrationCommand() *cobra.Command {
	return &cobra.Command{
		Use: "prepare-workspace-registration CONFIG OUTPUT",
		RunE: func(_ *cobra.Command, _ []string) error {
			return errors.New("workspace RKMS registration preparation requires reviewed Linux support")
		},
	}
}
