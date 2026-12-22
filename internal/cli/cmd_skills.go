package cli

import (
	"github.com/YoooClaw/cli/internal/clictx"
	"github.com/YoooClaw/cli/internal/errs"
	"github.com/YoooClaw/cli/internal/skills"
	"github.com/spf13/cobra"
)

func newSkillsCmd() *cobra.Command {
	c := &cobra.Command{Use: "skills", Short: "Manage bundled agent skills 🟢"}

	listCmd := &cobra.Command{Use: "list", Short: "List bundled skills and their trigger descriptions", Args: cobra.NoArgs, RunE: run(skillsList)}
	targetsCmd := &cobra.Command{Use: "targets", Short: "List supported skill directories and detected agents", Args: cobra.NoArgs, RunE: run(skillsTargets)}
	installCmd := &cobra.Command{Use: "install", Short: "Install bundled skills into the agent's skills directory (auto-detect by default)", Args: cobra.NoArgs, RunE: run(skillsInstall)}
	for _, cmd := range []*cobra.Command{listCmd, installCmd} {
		cmd.Flags().String("agent", "auto", "Target agent: auto|claude|codex|custom")
		cmd.Flags().String("target", "", "Target directory (overrides automatic detection)")
		cmd.Flags().String("edition", "", "Skill set: personal or enterprise. Defaults to personal on first install and keeps the current edition on upgrade")
	}
	installCmd.Flags().Bool("copy", false, "Copy files (bundled resources are always copied)")
	installCmd.Flags().Bool("force", false, "Replace existing skills with the same name")

	hooksCmd := &cobra.Command{Use: "hooks", Short: "Manage global Claude media hooks"}
	hooksRemove := &cobra.Command{Use: "remove", Short: "Remove CLI-managed Claude media hooks and retain other hooks", Args: cobra.NoArgs, RunE: run(func(_ *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
		if err := skills.ConfigureClaudeMediaHooks("", true); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "removed": "claude-media-hooks"}, nil
	})}
	hooksCmd.AddCommand(hooksRemove)
	c.AddCommand(listCmd, targetsCmd, installCmd, hooksCmd)
	return c
}

func skillEdition(cmd *cobra.Command, target string) (skills.Edition, error) {
	requested := flagStr(cmd, "edition")
	if cmd.Flags().Changed("edition") && requested == "" {
		return "", errs.New(errs.CodeInvalidArgument, "--edition must be personal or enterprise")
	}
	return skills.ResolveEdition(target, requested)
}

func skillsList(_ *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	// A catalog preview also works before the user has installed an agent.
	sel, err := skills.ResolveTarget(flagStr(cmd, "agent"), flagStr(cmd, "target"))
	if err != nil && (cmd.Flags().Changed("agent") || cmd.Flags().Changed("target")) {
		return nil, err
	}
	edition, err := skillEdition(cmd, sel.Target)
	if err != nil {
		return nil, err
	}
	list, err := skills.List()
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(list))
	for _, s := range list {
		if !s.AvailableIn(edition) {
			continue
		}
		items = append(items, map[string]any{"name": s.Name, "title": s.Title, "description": s.Description})
	}
	return map[string]any{
		"ok": true, "edition": edition, "count": len(items), "skills": items,
		"hint": "Run yoooclaw skills targets, then yoooclaw skills install --agent <agent>",
	}, nil
}

func skillsTargets(_ *clictx.Context, _ *cobra.Command, _ []string) (any, error) {
	targets := skills.Targets()
	items := make([]any, 0, len(targets))
	for _, t := range targets {
		items = append(items, map[string]any{
			"agent": t.Agent, "label": t.Label, "homeDir": t.HomeDir, "target": t.Target,
			"detected": t.Detected, "reason": t.Reason, "installCommand": t.InstallCommand,
		})
	}
	return map[string]any{
		"ok": true, "targets": items,
		"hint": "Automatic installation requires exactly one detected agent. Otherwise specify --agent or --target",
	}, nil
}

func skillsInstall(_ *clictx.Context, cmd *cobra.Command, _ []string) (any, error) {
	sel, err := skills.ResolveTarget(flagStr(cmd, "agent"), flagStr(cmd, "target"))
	if err != nil {
		return nil, err
	}
	edition, err := skillEdition(cmd, sel.Target)
	if err != nil {
		return nil, err
	}
	results, installed, err := skills.Install(sel.Target, flagBool(cmd, "force"), edition)
	if err != nil {
		return nil, err
	}
	if sel.Agent == "claude" {
		if err := skills.ConfigureClaudeMediaHooks(sel.Target, false); err != nil {
			return nil, err
		}
	}
	resultsAny := make([]any, 0, len(results))
	skipped := make([]any, 0)
	removed := make([]any, 0)
	for _, r := range results {
		m := map[string]any{"name": r.Name, "status": r.Status, "dest": r.Dest}
		if r.Reason != "" {
			m["reason"] = r.Reason
		}
		resultsAny = append(resultsAny, m)
		if r.Status == "skipped" {
			skipped = append(skipped, m)
		}
		if r.Status == "removed" {
			removed = append(removed, m)
		}
	}
	hint := "No new skills installed. Use --force to replace existing copies"
	if len(installed) > 0 || len(removed) > 0 {
		hint = "Restart the agent session to discover the skills. Rerun this command after CLI upgrades"
	}
	return map[string]any{
		"ok": true, "edition": edition, "agent": sel.Agent, "agentLabel": sel.AgentLabel, "target": sel.Target,
		"targetSource": sel.Source, "mode": "copy", "installed": installed,
		"removed": removed, "skipped": skipped, "results": resultsAny, "hint": hint,
	}, nil
}
