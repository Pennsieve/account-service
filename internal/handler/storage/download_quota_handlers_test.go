package storage_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/google/uuid"
	"github.com/pennsieve/account-service/internal/handler/storage"
	"github.com/pennsieve/account-service/internal/models"
	"github.com/pennsieve/account-service/internal/quota"
	"github.com/pennsieve/account-service/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type downloadQuotaFixture struct {
	ownerId     string
	nodeUuid    string
	workspaceId string
}

// setupDownloadQuotaTest creates an account, a storage node on it, and one
// attached workspace.
func setupDownloadQuotaTest(t *testing.T) downloadQuotaFixture {
	accountStore, storageNodeStore, wsStore := setupStorageHandlerTest(t)
	os.Setenv("STORAGE_NODE_QUOTA_TABLE", test.TEST_STORAGE_NODE_QUOTA_TABLE)
	ctx := context.Background()

	ownerId := "owner-" + test.GenerateTestId()
	account := createTestAccount(t, accountStore, ownerId)
	node := models.DynamoDBStorageNode{
		Uuid:            uuid.New().String(),
		Name:            "Quota Storage",
		AccountUuid:     account.Uuid,
		StorageLocation: "quota-bucket",
		ProviderType:    "s3",
		Status:          "Enabled",
		CreatedBy:       ownerId,
	}
	require.NoError(t, storageNodeStore.Put(ctx, node))

	workspaceId := "N:organization:" + uuid.New().String()
	require.NoError(t, wsStore.Insert(ctx, models.DynamoDBStorageNodeWorkspace{
		StorageNodeUuid: node.Uuid,
		WorkspaceId:     workspaceId,
		EnabledBy:       ownerId,
		EnabledAt:       "2024-01-01T00:00:00Z",
	}))

	return downloadQuotaFixture{ownerId: ownerId, nodeUuid: node.Uuid, workspaceId: workspaceId}
}

func downloadQuotaRequest(nodeUuid, scope, body, userId, orgId string) events.APIGatewayV2HTTPRequest {
	params := map[string]string{"id": nodeUuid}
	if scope != "" {
		params["scope"] = scope
	}
	return events.APIGatewayV2HTTPRequest{
		PathParameters: params,
		Body:           body,
		RequestContext: events.APIGatewayV2HTTPRequestContext{
			Authorizer: test.CreateTestAuthorizer(userId, orgId),
		},
	}
}

func TestDownloadQuota_OwnerPutGetListDelete(t *testing.T) {
	f := setupDownloadQuotaTest(t)
	ctx := context.Background()

	resp, err := storage.PutDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, "default",
		`{"userDailyBytes": 100000000000, "workspaceWeeklyBytes": 0, "notes": "after the 46 TB pull"}`, f.ownerId, ""))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, resp.Body)

	var row models.StorageNodeQuota
	require.NoError(t, json.Unmarshal([]byte(resp.Body), &row))
	assert.Equal(t, models.StorageQuotaScopeDefault, row.Scope)
	assert.Equal(t, f.ownerId, row.UpdatedBy)
	require.NotNil(t, row.WorkspaceWeeklyBytes, "an explicit 0 must be kept")
	assert.Equal(t, int64(0), *row.WorkspaceWeeklyBytes)

	resp, err = storage.PutDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, f.workspaceId,
		`{"userDailyBytes": 2000000000000}`, f.ownerId, ""))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, resp.Body)
	require.NoError(t, json.Unmarshal([]byte(resp.Body), &row))
	assert.Equal(t, models.StorageQuotaScopeWorkspace, row.Scope)
	assert.Equal(t, f.workspaceId, row.WorkspaceId)

	resp, err = storage.GetDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, f.workspaceId, "", f.ownerId, ""))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	resp, err = storage.ListDownloadQuotasHandler(ctx, downloadQuotaRequest(f.nodeUuid, "", "", f.ownerId, ""))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var list struct {
		StorageNodeUuid string                    `json:"storageNodeUuid"`
		Quotas          []models.StorageNodeQuota `json:"quotas"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp.Body), &list))
	assert.Equal(t, f.nodeUuid, list.StorageNodeUuid)
	assert.Len(t, list.Quotas, 2)

	resp, err = storage.DeleteDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, f.workspaceId, "", f.ownerId, ""))
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)

	resp, err = storage.GetDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, f.workspaceId, "", f.ownerId, ""))
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}

// The effective endpoint resolves workspace row -> default row -> platform.
// Re-putting a row without a field clears it back to inherit.
func TestDownloadQuota_EffectiveResolutionAndClear(t *testing.T) {
	f := setupDownloadQuotaTest(t)
	ctx := context.Background()

	effective := func(scope string) quota.EffectiveDownloadLimits {
		resp, err := storage.GetEffectiveDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, scope, "", f.ownerId, ""))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, resp.Body)
		var out struct {
			Limits quota.EffectiveDownloadLimits `json:"limits"`
		}
		require.NoError(t, json.Unmarshal([]byte(resp.Body), &out))
		return out.Limits
	}

	// No rows: platform defaults.
	limits := effective(f.workspaceId)
	assert.Equal(t, quota.PlatformUserDailyDownloadBytes, limits.UserDaily.Bytes)
	assert.Equal(t, quota.DownloadTierPlatform, limits.UserDaily.Source)
	assert.Equal(t, quota.PlatformWorkspaceWeeklyDownloadBytes, limits.WorkspaceWeekly.Bytes)

	put := func(scope, body string) {
		resp, err := storage.PutDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, scope, body, f.ownerId, ""))
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, resp.Body)
	}
	put("default", `{"userDailyBytes": 10, "workspaceWeeklyBytes": 100}`)
	put(f.workspaceId, `{"userDailyBytes": 0}`)

	limits = effective(f.workspaceId)
	assert.Equal(t, int64(0), limits.UserDaily.Bytes, "explicit 0 blocks")
	assert.Equal(t, quota.DownloadTierWorkspace, limits.UserDaily.Source)
	assert.Equal(t, int64(100), limits.WorkspaceWeekly.Bytes)
	assert.Equal(t, quota.DownloadTierDefault, limits.WorkspaceWeekly.Source)

	// The default scope shows what a workspace without an override gets.
	limits = effective("default")
	assert.Equal(t, int64(10), limits.UserDaily.Bytes)

	// Clearing the axis on the workspace row makes it inherit the default.
	put(f.workspaceId, `{"userDailyBytes": null, "notes": "cleared"}`)
	limits = effective(f.workspaceId)
	assert.Equal(t, int64(10), limits.UserDaily.Bytes)
	assert.Equal(t, quota.DownloadTierDefault, limits.UserDaily.Source)
}

func TestDownloadQuota_RejectsNegativeAndBadScope(t *testing.T) {
	f := setupDownloadQuotaTest(t)
	ctx := context.Background()

	for _, body := range []string{`{"userDailyBytes": -1}`, `{"workspaceWeeklyBytes": -5}`, `{"userDailyBytes": "1"}`} {
		resp, err := storage.PutDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, "default", body, f.ownerId, ""))
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, body)
	}

	for _, scope := range []string{"", "node", "me", "N:organization:", "N:user:abc"} {
		resp, err := storage.PutDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, scope, `{}`, f.ownerId, ""))
		require.NoError(t, err)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, scope)
	}
}

// Policy for a workspace that is not attached to the node would never apply.
func TestDownloadQuota_UnattachedWorkspaceNotFound(t *testing.T) {
	f := setupDownloadQuotaTest(t)
	ctx := context.Background()
	other := "N:organization:" + uuid.New().String()

	resp, err := storage.PutDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, other, `{"userDailyBytes": 1}`, f.ownerId, ""))
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	resp, err = storage.GetEffectiveDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, other, "", f.ownerId, ""))
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	// DELETE stays allowed so a row left behind by a detach can be removed.
	resp, err = storage.DeleteDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, other, "", f.ownerId, ""))
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, resp.StatusCode)
}

func TestDownloadQuota_UnknownNodeNotFound(t *testing.T) {
	f := setupDownloadQuotaTest(t)

	resp, err := storage.ListDownloadQuotasHandler(context.Background(),
		downloadQuotaRequest(uuid.New().String(), "", "", f.ownerId, ""))
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}

// A workspace member may read their workspace's effective limits, but nothing
// else: not the stored rows, not the default, and never write.
func TestDownloadQuota_MemberAccess(t *testing.T) {
	f := setupDownloadQuotaTest(t)
	ctx := context.Background()
	memberId := "member-" + test.GenerateTestId()

	resp, err := storage.GetEffectiveDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, f.workspaceId, "", memberId, f.workspaceId))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode, resp.Body)

	forbidden := []struct {
		name string
		call func() (events.APIGatewayV2HTTPResponse, error)
	}{
		{"effective default", func() (events.APIGatewayV2HTTPResponse, error) {
			return storage.GetEffectiveDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, "default", "", memberId, f.workspaceId))
		}},
		{"get row", func() (events.APIGatewayV2HTTPResponse, error) {
			return storage.GetDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, f.workspaceId, "", memberId, f.workspaceId))
		}},
		{"list", func() (events.APIGatewayV2HTTPResponse, error) {
			return storage.ListDownloadQuotasHandler(ctx, downloadQuotaRequest(f.nodeUuid, "", "", memberId, f.workspaceId))
		}},
		{"put", func() (events.APIGatewayV2HTTPResponse, error) {
			return storage.PutDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, f.workspaceId, `{"userDailyBytes": 999999999999999}`, memberId, f.workspaceId))
		}},
		{"delete", func() (events.APIGatewayV2HTTPResponse, error) {
			return storage.DeleteDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, f.workspaceId, "", memberId, f.workspaceId))
		}},
	}
	for _, c := range forbidden {
		resp, err := c.call()
		require.NoError(t, err, c.name)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, c.name)
	}

	// A member of another workspace may not read this one's limits.
	resp, err = storage.GetEffectiveDownloadQuotaHandler(ctx, downloadQuotaRequest(f.nodeUuid, f.workspaceId, "", memberId,
		"N:organization:"+uuid.New().String()))
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
}
