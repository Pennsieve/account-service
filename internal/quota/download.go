package quota

import (
	"github.com/pennsieve/account-service/internal/models"
)

// Download byte budgets on a storage node resolve axis by axis:
//
//	workspace row (LIMITS#WORKSPACE#{id}) -> node default (LIMITS#DEFAULT) -> platform default
//
// Unlike pipeline limits, the chain ends on a cap rather than unlimited. Egress
// from a bucket is billed whether or not anyone wrote a policy row, and one
// user pulling ~46 TB through signed links is what this exists to prevent.

// Platform defaults applied when neither the workspace row nor the node default
// sets an axis.
//
// download-service holds the AUTHORITATIVE copy of these values — it is what
// enforces them when signing links. These exist so the /effective endpoint can
// show the full resolution; if they change there, change them here too, or the
// endpoint will disagree with what download-service actually enforces.
const (
	// PlatformUserDailyDownloadBytes is 500 GB per user per UTC day.
	PlatformUserDailyDownloadBytes int64 = 500 * 1000 * 1000 * 1000
	// PlatformWorkspaceWeeklyDownloadBytes is 3 TB per workspace per ISO week.
	PlatformWorkspaceWeeklyDownloadBytes int64 = 3 * 1000 * 1000 * 1000 * 1000
)

// DownloadTier names which source supplied a resolved download axis.
type DownloadTier string

const (
	DownloadTierWorkspace DownloadTier = "workspace"
	DownloadTierDefault   DownloadTier = "node-default"
	DownloadTierPlatform  DownloadTier = "platform"
)

// ByteLimit is one resolved download axis: a byte count plus the tier that
// supplied it. Bytes is never nil after resolution — the platform default is
// the floor — and 0 means downloads are blocked.
type ByteLimit struct {
	Bytes  int64        `json:"bytes"`
	Source DownloadTier `json:"source"`
}

// EffectiveDownloadLimits is the fully resolved download policy for one
// workspace on one storage node.
type EffectiveDownloadLimits struct {
	// UserDaily bounds one user's downloads per UTC day.
	UserDaily ByteLimit `json:"userDaily"`
	// WorkspaceWeekly bounds the whole workspace's downloads per ISO week
	// (Monday 00:00 UTC).
	WorkspaceWeekly ByteLimit `json:"workspaceWeekly"`
}

// ResolveDownload applies the tiers to the rows on a storage node.
//
// defaultRow is the LIMITS#DEFAULT row, workspaceRow the workspace's
// LIMITS#WORKSPACE#{id} row. Either may be nil (absent). Passing a nil
// workspaceRow resolves what a workspace without an override gets.
func ResolveDownload(defaultRow, workspaceRow *models.StorageNodeQuota) EffectiveDownloadLimits {
	out := EffectiveDownloadLimits{
		UserDaily:       ByteLimit{Bytes: PlatformUserDailyDownloadBytes, Source: DownloadTierPlatform},
		WorkspaceWeekly: ByteLimit{Bytes: PlatformWorkspaceWeeklyDownloadBytes, Source: DownloadTierPlatform},
	}

	// Default first, then the workspace override wins where set.
	apply := func(row *models.StorageNodeQuota, tier DownloadTier) {
		if row == nil {
			return
		}
		if v := row.UserDailyBytes; v != nil {
			out.UserDaily = ByteLimit{Bytes: *v, Source: tier}
		}
		if v := row.WorkspaceWeeklyBytes; v != nil {
			out.WorkspaceWeekly = ByteLimit{Bytes: *v, Source: tier}
		}
	}
	apply(defaultRow, DownloadTierDefault)
	apply(workspaceRow, DownloadTierWorkspace)

	return out
}

// SplitDownloadRows sorts a storage node's policy rows (as returned by one
// begins_with query) into the default and the given workspace's override. Rows
// for other workspaces are ignored.
func SplitDownloadRows(rows []models.StorageNodeQuota, workspaceId string) (defaultRow, workspaceRow *models.StorageNodeQuota) {
	for i := range rows {
		r := &rows[i]
		if r.SK == models.StorageQuotaSKDefault {
			defaultRow = r
			continue
		}
		if ws, ok := models.WorkspaceIdFromStorageQuotaSK(r.SK); ok && ws == workspaceId && workspaceId != "" {
			workspaceRow = r
		}
	}
	return defaultRow, workspaceRow
}
