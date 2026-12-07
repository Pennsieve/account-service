package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	authclient "github.com/pennsieve/account-service/internal/authorizer"
	"github.com/pennsieve/account-service/internal/errors"
	"github.com/pennsieve/account-service/internal/models"
	"github.com/pennsieve/account-service/internal/quota"
	"github.com/pennsieve/account-service/internal/store_dynamodb"
	"github.com/pennsieve/account-service/internal/utils"
	"github.com/pennsieve/pennsieve-go-core/pkg/authorizer"
)

// Download byte budget endpoints.
//
//	GET    /storage-nodes/{id}/download-quotas                    (manager)
//	PUT    /storage-nodes/{id}/download-quotas/{scope}             (manager)
//	GET    /storage-nodes/{id}/download-quotas/{scope}             (manager)
//	DELETE /storage-nodes/{id}/download-quotas/{scope}             (manager)
//	GET    /storage-nodes/{id}/download-quotas/{scope}/effective   (manager, or a member of that workspace)
//
// `scope` is `default` or a workspace node id ("N:organization:..."). A
// manager is whoever may PATCH the storage node: the account owner, or a
// workspace admin with manage access on a workspace the node is attached to.
// download-service reads the table directly to enforce these when it signs
// links; this API is only how operators set and inspect them.

const workspaceScopePrefix = "N:organization:"

// resolveDownloadQuotaScopeSK maps a `scope` path segment to a sort key.
func resolveDownloadQuotaScopeSK(scope string) (sk string, workspaceId string, ok bool) {
	switch {
	case scope == models.StorageQuotaScopeDefault:
		return models.StorageQuotaSKDefault, "", true
	case strings.HasPrefix(scope, workspaceScopePrefix) && len(scope) > len(workspaceScopePrefix):
		return models.WorkspaceStorageQuotaSK(scope), scope, true
	default:
		return "", "", false
	}
}

// downloadQuotaAccess says who may pass initDownloadQuotaContext.
type downloadQuotaAccess int

const (
	// downloadQuotaManagerOnly admits whoever may PATCH the storage node.
	downloadQuotaManagerOnly downloadQuotaAccess = iota
	// downloadQuotaManagerOrMember additionally admits a member of the
	// workspace named by `scope` (never for the `default` scope).
	downloadQuotaManagerOrMember
)

// downloadQuotaCtx bundles the resolved access decision and the store.
type downloadQuotaCtx struct {
	CallerID        string
	StorageNodeUuid string
	Scope           string
	SK              string
	WorkspaceId     string
	Store           store_dynamodb.StorageNodeQuotaStore
}

// initDownloadQuotaContext resolves the node, the scope, and the access
// decision. scoped is false for the list route, which has no `scope` segment.
//
// requireAttached rejects a workspace scope whose workspace is not attached to
// the node with 404: policy for a workspace that cannot use the node would
// never apply. DELETE skips it so a row left behind by a detach can still be
// removed.
func initDownloadQuotaContext(ctx context.Context, request events.APIGatewayV2HTTPRequest, handlerName string,
	scoped bool, access downloadQuotaAccess, requireAttached bool) (*downloadQuotaCtx, *events.APIGatewayV2HTTPResponse) {

	respond := func(status int, err error) (*downloadQuotaCtx, *events.APIGatewayV2HTTPResponse) {
		return nil, &events.APIGatewayV2HTTPResponse{
			StatusCode: status,
			Body:       errors.ComputeHandlerError(handlerName, err),
		}
	}

	nodeId := request.PathParameters["id"]
	if nodeId == "" {
		return respond(http.StatusBadRequest, errors.ErrMissingNodeUuid)
	}

	var sk, workspaceId string
	scope := request.PathParameters["scope"]
	if scoped {
		var ok bool
		sk, workspaceId, ok = resolveDownloadQuotaScopeSK(scope)
		if !ok {
			return respond(http.StatusBadRequest,
				fmt.Errorf("scope is required (default | <workspace node id, N:organization:...>)"))
		}
	}

	quotaTable := os.Getenv("STORAGE_NODE_QUOTA_TABLE")
	if quotaTable == "" {
		log.Printf("STORAGE_NODE_QUOTA_TABLE env var not set")
		return respond(http.StatusInternalServerError, errors.ErrConfig)
	}

	claims := authorizer.ParseClaims(request.RequestContext.Authorizer.Lambda)
	userId := claims.UserClaim.NodeId
	callerOrg := ""
	if claims.OrgClaim != nil {
		callerOrg = claims.OrgClaim.NodeId
	}

	cfg, err := utils.LoadAWSConfig(ctx)
	if err != nil {
		log.Println(err.Error())
		return respond(http.StatusInternalServerError, errors.ErrConfig)
	}
	dynamoDBClient := dynamodb.NewFromConfig(cfg)

	storageNodeStore := store_dynamodb.NewStorageNodeDatabaseStore(dynamoDBClient, os.Getenv("STORAGE_NODES_TABLE"))
	node, err := storageNodeStore.GetById(ctx, nodeId)
	if err != nil {
		log.Printf("Error getting storage node: %v", err)
		return respond(http.StatusInternalServerError, errors.ErrDynamoDB)
	}
	if node.Uuid == "" {
		return respond(http.StatusNotFound, errors.ErrNotFound)
	}

	accountStore := store_dynamodb.NewAccountDatabaseStore(dynamoDBClient, os.Getenv("ACCOUNTS_TABLE"))
	account, err := accountStore.GetById(ctx, node.AccountUuid)
	if err != nil {
		log.Printf("Error getting account: %v", err)
		return respond(http.StatusInternalServerError, errors.ErrDynamoDB)
	}

	// Same gate as PATCH /storage-nodes/{id}: account owner, or a workspace
	// admin with manage access. Checked cheapest first — the admin and
	// membership checks each invoke the authorizer.
	memberRead := access == downloadQuotaManagerOrMember && workspaceId != ""
	allowed := account.UserId != "" && account.UserId == userId
	if !allowed && memberRead && callerOrg == workspaceId {
		// The gateway authorizer already established membership of the
		// caller's current workspace.
		allowed = true
	}
	if !allowed {
		allowed = canAdminManageNode(ctx, cfg, dynamoDBClient, userId, node.Uuid, node.AccountUuid)
	}
	if !allowed && memberRead {
		// The workspace is named in the path, not taken from the token: ask
		// the authorizer about membership of that workspace directly.
		isMember, err := authclient.VerifyOrganizationAccess(ctx, lambda.NewFromConfig(cfg), userId, workspaceId)
		if err != nil {
			log.Printf("Error verifying workspace membership: %v", err)
		}
		allowed = err == nil && isMember
	}
	if !allowed {
		return respond(http.StatusForbidden, errors.ErrForbidden)
	}

	// Checked after access so a caller who may not see the node learns nothing
	// about its attachments.
	if workspaceId != "" && requireAttached {
		wsStore := store_dynamodb.NewStorageNodeWorkspaceStore(dynamoDBClient, os.Getenv("STORAGE_NODE_WORKSPACE_TABLE"))
		attachment, err := wsStore.Get(ctx, node.Uuid, workspaceId)
		if err != nil {
			log.Printf("Error getting storage node workspace: %v", err)
			return respond(http.StatusInternalServerError, errors.ErrDynamoDB)
		}
		if attachment.StorageNodeUuid == "" {
			return respond(http.StatusNotFound,
				fmt.Errorf("workspace %s is not attached to storage node %s", workspaceId, node.Uuid))
		}
	}

	return &downloadQuotaCtx{
		CallerID:        userId,
		StorageNodeUuid: node.Uuid,
		Scope:           scope,
		SK:              sk,
		WorkspaceId:     workspaceId,
		Store:           store_dynamodb.NewStorageNodeQuotaStore(dynamoDBClient, quotaTable),
	}, nil
}

// putDownloadQuotaRequest is the body of PUT .../download-quotas/{scope}.
//
// Every field is optional and nil (or absent) clears that axis, letting it
// inherit from the next tier: workspace row -> default row -> platform default.
// An explicit 0 is a real cap meaning "block downloads".
type putDownloadQuotaRequest struct {
	UserDailyBytes       *int64 `json:"userDailyBytes"`
	WorkspaceWeeklyBytes *int64 `json:"workspaceWeeklyBytes"`
	Notes                string `json:"notes,omitempty"`
}

// validate rejects byte counts below zero. 0 is allowed: it blocks downloads.
func (b putDownloadQuotaRequest) validate() error {
	if b.UserDailyBytes != nil && *b.UserDailyBytes < 0 {
		return fmt.Errorf("userDailyBytes must be 0 or more")
	}
	if b.WorkspaceWeeklyBytes != nil && *b.WorkspaceWeeklyBytes < 0 {
		return fmt.Errorf("workspaceWeeklyBytes must be 0 or more")
	}
	return nil
}

// PutDownloadQuotaHandler creates or replaces one download policy row.
// PUT /storage-nodes/{id}/download-quotas/{scope}
//
// Required Permissions:
//   - Account owner, or a workspace admin with manage access on a workspace the
//     node is attached to (same as PATCH /storage-nodes/{id}).
func PutDownloadQuotaHandler(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	handlerName := "PutDownloadQuotaHandler"

	qctx, errResp := initDownloadQuotaContext(ctx, request, handlerName, true, downloadQuotaManagerOnly, true)
	if errResp != nil {
		return *errResp, nil
	}

	var body putDownloadQuotaRequest
	if err := json.Unmarshal([]byte(request.Body), &body); err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrUnmarshaling),
		}, nil
	}

	if err := body.validate(); err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, err),
		}, nil
	}

	row := models.StorageNodeQuota{
		PK:                   models.StorageNodeQuotaPK(qctx.StorageNodeUuid),
		SK:                   qctx.SK,
		StorageNodeUuid:      qctx.StorageNodeUuid,
		Scope:                models.StorageQuotaScopeDefault,
		WorkspaceId:          qctx.WorkspaceId,
		UserDailyBytes:       body.UserDailyBytes,
		WorkspaceWeeklyBytes: body.WorkspaceWeeklyBytes,
		Notes:                body.Notes,
		UpdatedBy:            qctx.CallerID,
		UpdatedAt:            time.Now().UTC().Format(time.RFC3339),
	}
	if qctx.WorkspaceId != "" {
		row.Scope = models.StorageQuotaScopeWorkspace
	}

	if err := qctx.Store.Put(ctx, row); err != nil {
		log.Printf("Error putting storage node quota: %v", err)
		log.Printf("AUDIT action=put_download_quota result=failure caller=%q storageNode=%q scope=%q error=%q",
			qctx.CallerID, qctx.StorageNodeUuid, qctx.Scope, err.Error())
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrDynamoDB),
		}, nil
	}

	// Audit trail of admin changes to download policy. Axes are logged as
	// value-or-null so the entry distinguishes an explicit 0 (block downloads)
	// from a cleared axis (inherits from the next tier).
	log.Printf("AUDIT action=put_download_quota result=success caller=%q storageNode=%q scope=%q userDailyBytes=%s workspaceWeeklyBytes=%s",
		qctx.CallerID, qctx.StorageNodeUuid, qctx.Scope,
		formatNullableBytes(row.UserDailyBytes),
		formatNullableBytes(row.WorkspaceWeeklyBytes))

	out, _ := json.Marshal(row)
	return events.APIGatewayV2HTTPResponse{StatusCode: http.StatusOK, Body: string(out)}, nil
}

// formatNullableBytes renders an optional byte limit for audit log lines.
// `null` means the axis is unset on this row; a number is an explicit limit
// (including 0, which blocks downloads).
func formatNullableBytes(v *int64) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprintf("%d", *v)
}

// GetDownloadQuotaHandler returns one stored policy row, or 404 if not set.
// GET /storage-nodes/{id}/download-quotas/{scope}
//
// Required Permissions:
// - Account owner, or a workspace admin with manage access.
func GetDownloadQuotaHandler(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	handlerName := "GetDownloadQuotaHandler"

	qctx, errResp := initDownloadQuotaContext(ctx, request, handlerName, true, downloadQuotaManagerOnly, true)
	if errResp != nil {
		return *errResp, nil
	}

	row, err := qctx.Store.Get(ctx, qctx.StorageNodeUuid, qctx.SK)
	if err != nil {
		log.Printf("Error getting storage node quota: %v", err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrDynamoDB),
		}, nil
	}
	if row.PK == "" {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusNotFound,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrNotFound),
		}, nil
	}

	out, _ := json.Marshal(row)
	return events.APIGatewayV2HTTPResponse{StatusCode: http.StatusOK, Body: string(out)}, nil
}

// ListDownloadQuotasHandler returns every policy row on the storage node.
// GET /storage-nodes/{id}/download-quotas
//
// Required Permissions:
// - Account owner, or a workspace admin with manage access.
func ListDownloadQuotasHandler(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	handlerName := "ListDownloadQuotasHandler"

	qctx, errResp := initDownloadQuotaContext(ctx, request, handlerName, false, downloadQuotaManagerOnly, false)
	if errResp != nil {
		return *errResp, nil
	}

	rows, err := qctx.Store.ListForNode(ctx, qctx.StorageNodeUuid)
	if err != nil {
		log.Printf("Error listing storage node quotas: %v", err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrDynamoDB),
		}, nil
	}
	if rows == nil {
		rows = []models.StorageNodeQuota{}
	}

	out, _ := json.Marshal(map[string]interface{}{
		"storageNodeUuid": qctx.StorageNodeUuid,
		"quotas":          rows,
	})
	return events.APIGatewayV2HTTPResponse{StatusCode: http.StatusOK, Body: string(out)}, nil
}

// DeleteDownloadQuotaHandler removes one policy row, so every axis it set
// inherits again.
// DELETE /storage-nodes/{id}/download-quotas/{scope}
//
// Required Permissions:
// - Account owner, or a workspace admin with manage access.
//
// A workspace scope need not be attached any more: a row left behind after a
// detach must still be removable.
func DeleteDownloadQuotaHandler(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	handlerName := "DeleteDownloadQuotaHandler"

	qctx, errResp := initDownloadQuotaContext(ctx, request, handlerName, true, downloadQuotaManagerOnly, false)
	if errResp != nil {
		return *errResp, nil
	}

	if err := qctx.Store.Delete(ctx, qctx.StorageNodeUuid, qctx.SK); err != nil {
		log.Printf("Error deleting storage node quota: %v", err)
		log.Printf("AUDIT action=delete_download_quota result=failure caller=%q storageNode=%q scope=%q error=%q",
			qctx.CallerID, qctx.StorageNodeUuid, qctx.Scope, err.Error())
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrDynamoDB),
		}, nil
	}

	// Deleting policy can loosen limits, so it is squarely audit-worthy.
	log.Printf("AUDIT action=delete_download_quota result=success caller=%q storageNode=%q scope=%q",
		qctx.CallerID, qctx.StorageNodeUuid, qctx.Scope)

	return events.APIGatewayV2HTTPResponse{StatusCode: http.StatusNoContent}, nil
}

// effectiveDownloadQuotaResponse is the resolved policy plus its per-axis
// source attribution. WorkspaceId is empty for the `default` scope, which shows
// what a workspace without an override gets.
type effectiveDownloadQuotaResponse struct {
	StorageNodeUuid string                        `json:"storageNodeUuid"`
	WorkspaceId     string                        `json:"workspaceId,omitempty"`
	Limits          quota.EffectiveDownloadLimits `json:"limits"`
}

// GetEffectiveDownloadQuotaHandler returns the resolved download limits for a
// scope, including the platform defaults, with per-axis source attribution.
// GET /storage-nodes/{id}/download-quotas/{scope}/effective
//
// This is what the frontend reads to explain a refused download, and what an
// operator uses to confirm an override took effect.
//
// Required Permissions:
// - `default` scope: account owner, or a workspace admin with manage access.
// - A workspace scope: the same, or a member of that workspace.
func GetEffectiveDownloadQuotaHandler(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	handlerName := "GetEffectiveDownloadQuotaHandler"

	qctx, errResp := initDownloadQuotaContext(ctx, request, handlerName, true, downloadQuotaManagerOrMember, true)
	if errResp != nil {
		return *errResp, nil
	}

	// One query returns the default and the override.
	rows, err := qctx.Store.ListForNode(ctx, qctx.StorageNodeUuid)
	if err != nil {
		log.Printf("Error listing storage node quotas: %v", err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrDynamoDB),
		}, nil
	}

	defaultRow, workspaceRow := quota.SplitDownloadRows(rows, qctx.WorkspaceId)

	out, _ := json.Marshal(effectiveDownloadQuotaResponse{
		StorageNodeUuid: qctx.StorageNodeUuid,
		WorkspaceId:     qctx.WorkspaceId,
		Limits:          quota.ResolveDownload(defaultRow, workspaceRow),
	})
	return events.APIGatewayV2HTTPResponse{StatusCode: http.StatusOK, Body: string(out)}, nil
}
