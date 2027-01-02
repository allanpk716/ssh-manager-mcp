package cli

import (
	"ssh-manager-mcp/internal/autoupdate"
	"ssh-manager-mcp/internal/buildinfo"
	"ssh-manager-mcp/internal/updater"
)

func clientVersionHint(state clientVersionState, instance string) string {
	if !state.IsClient || state.Snapshot == nil {
		return ""
	}
	if state.Instance != "" {
		instance = state.Instance
	}
	return updater.VersionMismatchHintDetailed(
		buildinfo.Version,
		state.Snapshot.RecommendedVersion,
		state.AuthorityTooOld(),
		state.Snapshot.ClientAutoUpdate,
		autoupdate.FailureTextForInstance(instance),
	)
}
