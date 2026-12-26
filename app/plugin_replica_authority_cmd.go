package app

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/yogasw/wick/internal/replication"
)

// These hidden host commands retain the original wire aliases for installed
// service binaries. They are not plugin exec and do not grant local authority.
func pluginReplicaAuthorityInitCmd() *cobra.Command {
	var path string
	cmd := &cobra.Command{Use: "replica-authority-init", Aliases: []string{"control-plane-provision-replica"}, Short: "Initialize approved local replica authority", Hidden: true, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if path == "" {
			return errors.New("protected replica trust file required")
		}
		if err := replication.InitializeCoreAuthority(path); err != nil {
			return errors.New("approved replica provisioning failed or already initialized")
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Approved replica authority initialized. Core trust remains opt-in.")
		return nil
	}}
	cmd.Flags().StringVar(&path, "trust-file", "", "protected, signed connected-profile trust manifest")
	return cmd
}

// Internal installer hooks. The proposal contains public commitments only;
// final activation refuses an unsigned or changed policy/identity.
func pluginReplicaAuthoritySetupCmd(complete bool) *cobra.Command {
	var trust, draft, out string
	name, legacyName := "replica-authority-prepare", "control-plane-prepare-replica"
	if complete {
		name, legacyName = "replica-authority-complete", "control-plane-complete-replica"
	}
	cmd := &cobra.Command{Use: name, Aliases: []string{legacyName}, Hidden: true, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if trust == "" || draft == "" || out == "" {
			return errors.New("protected replica setup paths required")
		}
		var e error
		if complete {
			e = replication.CompleteCoreProposal(trust, draft, out)
		} else {
			e = replication.PrepareCoreProposal(trust, draft, out)
		}
		if e != nil {
			return errors.New("replica setup unavailable or approval does not match protected policy")
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Replica setup step verified.")
		return nil
	}}
	cmd.Flags().StringVar(&trust, "trust-file", "", "protected pinned trust manifest")
	cmd.Flags().StringVar(&draft, "draft", "", "protected private local mapping draft")
	flag := "proposal"
	if complete {
		flag = "approval"
	}
	cmd.Flags().StringVar(&out, flag, "", "protected public commitment or exact approved result")
	return cmd
}
