package cmd

import (
	"fmt"

	"github.com/ente/cli/pkg"
	"github.com/spf13/cobra"
)

var peopleCmd = &cobra.Command{
	Use:   "people",
	Short: "Export or import face recognition people (names and face assignments)",
	Long: `Copy people between Ente Photos accounts that see the same photos.

People reference faces by face ID (file ID + face box). Accounts that share
the same albums get the same face IDs from the shared ML index, so a person
exported from one account resolves to the same faces in the other.

Both accounts must first be added to the CLI with 'ente account add'.`,
}

var peopleExportCmd = &cobra.Command{
	Use:   "export <output.json>",
	Short: "Export all people of a photos account to a decrypted JSON file",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		email, _ := cmd.Flags().GetString("email")
		if email == "" {
			return fmt.Errorf("--email is required")
		}
		return ctrl.ExportPeople(email, args[0])
	},
}

var peopleImportCmd = &cobra.Command{
	Use:   "import <input.json>",
	Short: "Create the people from an export file in another photos account",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		email, _ := cmd.Flags().GetString("email")
		if email == "" {
			return fmt.Errorf("--email is required")
		}
		dryRun, _ := cmd.Flags().GetBool("dry-run")
		update, _ := cmd.Flags().GetBool("update-existing")
		keepLinks, _ := cmd.Flags().GetBool("keep-contact-links")
		yes, _ := cmd.Flags().GetBool("yes")
		return ctrl.ImportPeople(email, args[0], pkg.PeopleImportOptions{
			DryRun:           dryRun,
			UpdateExisting:   update,
			KeepContactLinks: keepLinks,
			AssumeYes:        yes,
		})
	},
}

var peopleCheckCmd = &cobra.Command{
	Use:   "check",
	Short: "List unnamed people and photos where faces look wrongly assigned",
	Long: `Report people without a name, photos in which the same person is
assigned to more than one face, and faces assigned to more than one person.

File names and albums are resolved from the local index that 'ente export'
maintains; without it only file IDs are shown.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		email, _ := cmd.Flags().GetString("email")
		if email == "" {
			return fmt.Errorf("--email is required")
		}
		from, _ := cmd.Flags().GetString("from")
		limit, _ := cmd.Flags().GetInt("limit")
		return ctrl.CheckPeople(email, pkg.PeopleCheckOptions{FromFile: from, Limit: limit})
	},
}

var peopleFixCmd = &cobra.Command{
	Use:   "fix",
	Short: "Move wrongly assigned faces to the right person",
	Long: `Read face corrections as JSON lines from stdin and answer each with a JSON line:

  {"id":"1","faces":[{"face":"<face ID>","from":["<person ID>"],"to":"<person ID>"}]}

An empty "to" only removes the face, and clustering may assign it again. Add
"ignore":true to also move it to a hidden, unnamed person, as the apps do when
you ignore someone. A face that meanwhile belongs to a person
not listed in "from" is reported as a conflict and left alone. Nothing is
changed unless --write is given.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		email, _ := cmd.Flags().GetString("email")
		write, _ := cmd.Flags().GetBool("write")
		return ctrl.FixPeople(email, cmd.InOrStdin(), cmd.OutOrStdout(), pkg.PeopleFixOptions{Write: write})
	},
}

func init() {
	peopleExportCmd.Flags().String("email", "", "email of the source photos account")
	peopleImportCmd.Flags().String("email", "", "email of the target photos account")
	peopleImportCmd.Flags().Bool("dry-run", false, "show what would be imported without changing anything")
	peopleImportCmd.Flags().Bool("update-existing", false, "overwrite target people with the same name or imported earlier")
	peopleImportCmd.Flags().Bool("keep-contact-links", false, "keep the email/userID link of a person to an Ente user")
	peopleImportCmd.Flags().BoolP("yes", "y", false, "do not ask for confirmation")
	peopleCheckCmd.Flags().String("email", "", "email of the photos account")
	peopleCheckCmd.Flags().String("from", "", "analyse an export file instead of fetching people from the server")
	peopleCheckCmd.Flags().Int("limit", 10, "max files listed per unnamed person (0 = all)")

	peopleFixCmd.Flags().String("email", "", "email of the photos account (optional if there is only one)")
	peopleFixCmd.Flags().Bool("write", false, "apply the corrections instead of only reporting them")

	rootCmd.AddCommand(peopleCmd)
	peopleCmd.AddCommand(peopleExportCmd, peopleImportCmd, peopleCheckCmd, peopleFixCmd)
}
