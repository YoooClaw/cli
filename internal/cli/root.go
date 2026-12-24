// Package cli 装配 yoooclaw CLI 的命令树（cobra）。
package cli

import (
	"fmt"
	"os"

	"github.com/YoooClaw/cli/internal/version"
	"github.com/spf13/cobra"
)

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "yoooclaw",
		Short:         "yoooclaw CLI",
		Long:          "YoooClaw CLI and standalone daemon for mobile notifications, Relay tunnels, and lighting rules.",
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetVersionTemplate("{{.Version}}\n")

	// 全局 flags（对所有命令生效）。
	root.PersistentFlags().String("profile", "", "Select a profile (defaults to default)")
	root.PersistentFlags().String("format", "", "Output format: json|pretty|table|ndjson (pretty on a TTY, json in a pipe)")
	root.PersistentFlags().Bool("quiet", false, "Suppress progress logs and print only the result")
	root.PersistentFlags().Bool("no-color", false, "Disable terminal colors")

	root.AddCommand(
		newConfigCmd(),
		newLocaleCmd(),
		newEnvCmd(),
		newProfileCmd(),
		newAuthCmd(),
		newOwnerCmd(),
		newDaemonCmd(),
		newNotificationCmd(),
		newContextDataCmd("calendar", "calendars"),
		newContextDataCmd("location", "locations"),
		newContextDataCmd("health-data", "health-data"),
		newSyncCmd(),
		newRecordingCmd(),
		newVoiceCmd(),
		newImageCmd(),
		newDataCmd(),
		newSyncedWebPageCmd(),
		newMonitorCmd(),
		newLightCmd(),
		newLightruleCmd(),
		newTodoCmd(),
		newShareCmd(),
		newKnowledgeCmd(),
		newRemindersCmd(),
		newTunnelCmd(),
		newGatewayCmd(),
		newAPICmd(),
		newLogCmd(),
		newMigrateCmd(),
		newTransferCmd(),
		newUpdateCmd(),
		newSkillsCmd(),
		newDoctorCmd(),
		newUninstallCmd(),
		newInitialLocaleCmd(),
	)
	return root
}

// Execute 构建 root 命令并运行。
func Execute() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	os.Exit(exitCode)
}
