package store_dynamodb_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/pennsieve/account-service/internal/models"
	"github.com/pennsieve/account-service/internal/quota"
	"github.com/pennsieve/account-service/internal/store_dynamodb"
	"github.com/pennsieve/account-service/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupStorageNodeQuotaStoreTest(t *testing.T) store_dynamodb.StorageNodeQuotaStore {
	// Unique node uuids per test keep rows isolated on the shared table.
	return store_dynamodb.NewStorageNodeQuotaStore(test.GetTestClient(), test.TEST_STORAGE_NODE_QUOTA_TABLE)
}

func b64(v int64) *int64 { return &v }

const testQuotaWorkspace = "N:organization:aaaaaaaa-0000-0000-0000-000000000001"

func TestStorageNodeQuotaStore_PutGet(t *testing.T) {
	store := setupStorageNodeQuotaStoreTest(t)
	ctx := context.Background()
	nodeUuid := uuid.NewString()

	require.NoError(t, store.Put(ctx, models.StorageNodeQuota{
		PK:                   models.StorageNodeQuotaPK(nodeUuid),
		SK:                   models.WorkspaceStorageQuotaSK(testQuotaWorkspace),
		StorageNodeUuid:      nodeUuid,
		Scope:                models.StorageQuotaScopeWorkspace,
		WorkspaceId:          testQuotaWorkspace,
		UserDailyBytes:       b64(1_000_000_000_000),
		WorkspaceWeeklyBytes: b64(10_000_000_000_000),
		UpdatedBy:            "admin-1",
	}))

	got, err := store.Get(ctx, nodeUuid, models.WorkspaceStorageQuotaSK(testQuotaWorkspace))
	require.NoError(t, err)
	assert.Equal(t, nodeUuid, got.StorageNodeUuid)
	assert.Equal(t, models.StorageQuotaScopeWorkspace, got.Scope)
	assert.Equal(t, testQuotaWorkspace, got.WorkspaceId)
	require.NotNil(t, got.UserDailyBytes)
	assert.Equal(t, int64(1_000_000_000_000), *got.UserDailyBytes)
	require.NotNil(t, got.WorkspaceWeeklyBytes)
	assert.Equal(t, int64(10_000_000_000_000), *got.WorkspaceWeeklyBytes)
	assert.Equal(t, "admin-1", got.UpdatedBy)
}

// An absent row is a valid state meaning "inherit", so a miss must be the zero
// value with no error.
func TestStorageNodeQuotaStore_GetMissingIsZeroValue(t *testing.T) {
	store := setupStorageNodeQuotaStoreTest(t)

	got, err := store.Get(context.Background(), uuid.NewString(), models.StorageQuotaSKDefault)
	require.NoError(t, err)
	assert.Empty(t, got.PK)
	assert.Nil(t, got.UserDailyBytes)
}

// A nil axis must round-trip as absent and an explicit 0 as 0 — otherwise
// "inherit" and "block downloads" would be confused.
func TestStorageNodeQuotaStore_NilAndZeroRoundTrip(t *testing.T) {
	store := setupStorageNodeQuotaStoreTest(t)
	ctx := context.Background()
	nodeUuid := uuid.NewString()

	require.NoError(t, store.Put(ctx, models.StorageNodeQuota{
		PK:              models.StorageNodeQuotaPK(nodeUuid),
		SK:              models.StorageQuotaSKDefault,
		StorageNodeUuid: nodeUuid,
		Scope:           models.StorageQuotaScopeDefault,
		UserDailyBytes:  b64(0),
		// WorkspaceWeeklyBytes deliberately nil
	}))

	got, err := store.Get(ctx, nodeUuid, models.StorageQuotaSKDefault)
	require.NoError(t, err)
	require.NotNil(t, got.UserDailyBytes, "0 must not be stored as absent")
	assert.Equal(t, int64(0), *got.UserDailyBytes)
	assert.Nil(t, got.WorkspaceWeeklyBytes, "unset axis must stay unset")
}

// ListForNode is how resolution gets the default and the override in one round
// trip, and must not leak another node's rows.
func TestStorageNodeQuotaStore_ListForNode(t *testing.T) {
	store := setupStorageNodeQuotaStoreTest(t)
	ctx := context.Background()
	nodeUuid, otherNode := uuid.NewString(), uuid.NewString()

	require.NoError(t, store.Put(ctx, models.StorageNodeQuota{
		PK: models.StorageNodeQuotaPK(nodeUuid), SK: models.StorageQuotaSKDefault,
		StorageNodeUuid: nodeUuid, Scope: models.StorageQuotaScopeDefault, UserDailyBytes: b64(100),
	}))
	require.NoError(t, store.Put(ctx, models.StorageNodeQuota{
		PK: models.StorageNodeQuotaPK(nodeUuid), SK: models.WorkspaceStorageQuotaSK(testQuotaWorkspace),
		StorageNodeUuid: nodeUuid, Scope: models.StorageQuotaScopeWorkspace, WorkspaceId: testQuotaWorkspace,
		WorkspaceWeeklyBytes: b64(5000),
	}))
	require.NoError(t, store.Put(ctx, models.StorageNodeQuota{
		PK: models.StorageNodeQuotaPK(otherNode), SK: models.StorageQuotaSKDefault,
		StorageNodeUuid: otherNode, UserDailyBytes: b64(1),
	}))

	rows, err := store.ListForNode(ctx, nodeUuid)
	require.NoError(t, err)
	require.Len(t, rows, 2)

	limits := quota.ResolveDownload(quota.SplitDownloadRows(rows, testQuotaWorkspace))
	assert.Equal(t, int64(100), limits.UserDaily.Bytes)
	assert.Equal(t, quota.DownloadTierDefault, limits.UserDaily.Source)
	assert.Equal(t, int64(5000), limits.WorkspaceWeekly.Bytes)
	assert.Equal(t, quota.DownloadTierWorkspace, limits.WorkspaceWeekly.Source)

	empty, err := store.ListForNode(ctx, uuid.NewString())
	require.NoError(t, err)
	assert.Empty(t, empty)
}

func TestStorageNodeQuotaStore_Delete(t *testing.T) {
	store := setupStorageNodeQuotaStoreTest(t)
	ctx := context.Background()
	nodeUuid := uuid.NewString()
	sk := models.WorkspaceStorageQuotaSK(testQuotaWorkspace)

	require.NoError(t, store.Put(ctx, models.StorageNodeQuota{
		PK: models.StorageNodeQuotaPK(nodeUuid), SK: sk,
		StorageNodeUuid: nodeUuid, WorkspaceId: testQuotaWorkspace, UserDailyBytes: b64(5),
	}))
	require.NoError(t, store.Delete(ctx, nodeUuid, sk))

	got, err := store.Get(ctx, nodeUuid, sk)
	require.NoError(t, err)
	assert.Empty(t, got.PK)

	// Deleting an absent row is not an error — makes the endpoint idempotent.
	assert.NoError(t, store.Delete(ctx, nodeUuid, sk))
}
