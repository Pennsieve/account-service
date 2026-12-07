package quota

import (
	"testing"

	"github.com/pennsieve/account-service/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func bytes(v int64) *int64 { return &v }

const testWorkspace = "N:organization:11111111-1111-1111-1111-111111111111"

func storageDefaultRow(nodeUuid string) *models.StorageNodeQuota {
	return &models.StorageNodeQuota{
		PK:              models.StorageNodeQuotaPK(nodeUuid),
		SK:              models.StorageQuotaSKDefault,
		StorageNodeUuid: nodeUuid,
		Scope:           models.StorageQuotaScopeDefault,
	}
}

func storageWorkspaceRow(nodeUuid, workspaceId string) *models.StorageNodeQuota {
	return &models.StorageNodeQuota{
		PK:              models.StorageNodeQuotaPK(nodeUuid),
		SK:              models.WorkspaceStorageQuotaSK(workspaceId),
		StorageNodeUuid: nodeUuid,
		Scope:           models.StorageQuotaScopeWorkspace,
		WorkspaceId:     workspaceId,
	}
}

// With no rows, a storage node must land on the platform defaults — not on
// unlimited. Egress is billed either way; an unconfigured bucket is exactly the
// one that let a single user pull ~46 TB.
func TestDownloadNoRowsMeansPlatformDefault(t *testing.T) {
	limits := ResolveDownload(nil, nil)

	assert.Equal(t, PlatformUserDailyDownloadBytes, limits.UserDaily.Bytes)
	assert.Equal(t, DownloadTierPlatform, limits.UserDaily.Source)
	assert.Equal(t, PlatformWorkspaceWeeklyDownloadBytes, limits.WorkspaceWeekly.Bytes)
	assert.Equal(t, DownloadTierPlatform, limits.WorkspaceWeekly.Source)
}

func TestPlatformDefaultValues(t *testing.T) {
	assert.Equal(t, int64(500_000_000_000), PlatformUserDailyDownloadBytes)
	assert.Equal(t, int64(3_000_000_000_000), PlatformWorkspaceWeeklyDownloadBytes)
}

// An explicit 0 blocks downloads; it must not fall through to a default.
func TestDownloadExplicitZeroBlocks(t *testing.T) {
	dr := storageDefaultRow("node-1")
	dr.UserDailyBytes = bytes(0)

	limits := ResolveDownload(dr, nil)

	assert.Equal(t, int64(0), limits.UserDaily.Bytes)
	assert.Equal(t, DownloadTierDefault, limits.UserDaily.Source)
	assert.Equal(t, DownloadTierPlatform, limits.WorkspaceWeekly.Source)
}

func TestDownloadWorkspaceRowOverridesDefault(t *testing.T) {
	dr := storageDefaultRow("node-1")
	dr.UserDailyBytes = bytes(100)
	dr.WorkspaceWeeklyBytes = bytes(1000)
	wr := storageWorkspaceRow("node-1", testWorkspace)
	wr.UserDailyBytes = bytes(5000)

	limits := ResolveDownload(dr, wr)

	// The workspace row raises the daily cap; weekly falls back to the default.
	assert.Equal(t, int64(5000), limits.UserDaily.Bytes)
	assert.Equal(t, DownloadTierWorkspace, limits.UserDaily.Source)
	assert.Equal(t, int64(1000), limits.WorkspaceWeekly.Bytes)
	assert.Equal(t, DownloadTierDefault, limits.WorkspaceWeekly.Source)
}

// A workspace row with an axis unset falls past an absent default to the
// platform value.
func TestDownloadFallbackIsAxisByAxis(t *testing.T) {
	wr := storageWorkspaceRow("node-1", testWorkspace)
	wr.WorkspaceWeeklyBytes = bytes(42)

	limits := ResolveDownload(nil, wr)

	assert.Equal(t, PlatformUserDailyDownloadBytes, limits.UserDaily.Bytes)
	assert.Equal(t, DownloadTierPlatform, limits.UserDaily.Source)
	assert.Equal(t, int64(42), limits.WorkspaceWeekly.Bytes)
	assert.Equal(t, DownloadTierWorkspace, limits.WorkspaceWeekly.Source)
}

func TestSplitDownloadRows(t *testing.T) {
	other := "N:organization:22222222-2222-2222-2222-222222222222"
	rows := []models.StorageNodeQuota{
		*storageWorkspaceRow("node-1", other),
		*storageDefaultRow("node-1"),
		*storageWorkspaceRow("node-1", testWorkspace),
	}

	dr, wr := SplitDownloadRows(rows, testWorkspace)
	require.NotNil(t, dr)
	require.NotNil(t, wr)
	assert.Equal(t, models.StorageQuotaSKDefault, dr.SK)
	assert.Equal(t, testWorkspace, wr.WorkspaceId)

	// Another workspace's override must never apply.
	_, wr = SplitDownloadRows(rows[:2], testWorkspace)
	assert.Nil(t, wr)

	// No workspace selects only the default.
	dr, wr = SplitDownloadRows(rows, "")
	assert.NotNil(t, dr)
	assert.Nil(t, wr)
}

func TestWorkspaceIdFromStorageQuotaSK(t *testing.T) {
	ws, ok := models.WorkspaceIdFromStorageQuotaSK(models.WorkspaceStorageQuotaSK(testWorkspace))
	assert.True(t, ok)
	assert.Equal(t, testWorkspace, ws)

	_, ok = models.WorkspaceIdFromStorageQuotaSK(models.StorageQuotaSKDefault)
	assert.False(t, ok)

	assert.Equal(t, "LIMITS#WORKSPACE#"+testWorkspace, models.WorkspaceStorageQuotaSK(testWorkspace))
	assert.Equal(t, "NODE#abc", models.StorageNodeQuotaPK("abc"))
}

func TestStorageNodeQuotaIsEmpty(t *testing.T) {
	assert.True(t, models.StorageNodeQuota{Notes: "only notes"}.IsEmpty())
	assert.False(t, models.StorageNodeQuota{UserDailyBytes: bytes(0)}.IsEmpty(),
		"an explicit 0 is a limit")
	assert.False(t, models.StorageNodeQuota{WorkspaceWeeklyBytes: bytes(1)}.IsEmpty())
}
