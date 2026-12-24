package pqwrap

import "github.com/spf13/cobra"

// Command provides offline key provisioning without opening Wick's database.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pq",
		Short: "Provision hybrid ML-KEM-768 + X25519 encryption keys",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "keygen PRIVATE",
		Short: "Generate an owner-only private key file",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return generate(args[0])
		},
	}, &cobra.Command{
		Use:   "public PRIVATE PUBLIC",
		Short: "Export the recipient public key",
		Args:  cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			return exportPublic(args[0], args[1])
		},
	}, &cobra.Command{
		Use:   "bundle PUBLIC BUNDLE",
		Short: "Seal a new deployment key for the recipient",
		Args:  cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			return createBundle(args[0], args[1])
		},
	})
	cmd.AddCommand(workspaceRegistrationCommand())
	return cmd
}
