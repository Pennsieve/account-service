package models

import (
	"strings"

	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Download byte budgets for a storage node.
//
// Signed download links are served straight from the bucket, so every byte a
// user pulls is egress on the bucket owner's bill — and for the platform's own
// buckets, on Pennsieve's. These rows cap how much may be signed for. account-
// service owns the policy and its API; download-service reads the table
// directly when it signs links and enforces it there.
//
// Same shape as the compute node pipeline quotas (see NodeQuota), with the
// workspace taking the place of the user as the override tier:
//
//	pk = NODE#{storageNodeUuid}
//	sk = LIMITS#DEFAULT                      <- applies to every workspace on the node
//	     LIMITS#WORKSPACE#{workspaceNodeId}  <- override for one workspace
//
// One begins_with(sk, "LIMITS#") query returns the default and every override,
// so resolution costs a single round trip.
const (
	// StorageQuotaSKDefault is the row applied to every workspace on the node.
	StorageQuotaSKDefault = "LIMITS#DEFAULT"

	storageQuotaSKPrefix          = "LIMITS#"
	storageQuotaSKWorkspacePrefix = "LIMITS#WORKSPACE#"
)

// Scope discriminators stored on the row for readability in the console and in
// API responses.
const (
	StorageQuotaScopeDefault   = "default"
	StorageQuotaScopeWorkspace = "workspace"
)

// StorageNodeQuotaPK is the partition key for every limit row on a storage node.
func StorageNodeQuotaPK(storageNodeUuid string) string {
	return "NODE#" + storageNodeUuid
}

// WorkspaceStorageQuotaSK is the sort key for one workspace's override on a
// storage node. workspaceId is the workspace node id ("N:organization:...").
func WorkspaceStorageQuotaSK(workspaceId string) string {
	return storageQuotaSKWorkspacePrefix + workspaceId
}

// StorageQuotaSKPrefix is the begins_with prefix that selects every limit row
// on a storage node.
func StorageQuotaSKPrefix() string {
	return storageQuotaSKPrefix
}

// WorkspaceIdFromStorageQuotaSK extracts the workspace id from an override sort
// key, reporting false for the default row.
func WorkspaceIdFromStorageQuotaSK(sk string) (string, bool) {
	if !strings.HasPrefix(sk, storageQuotaSKWorkspacePrefix) {
		return "", false
	}
	return strings.TrimPrefix(sk, storageQuotaSKWorkspacePrefix), true
}

// StorageNodeQuota is one row of download policy on a storage node. Which scope
// it applies to is determined by its sort key.
//
// Every limit field is a pointer, and nil means "this row sets no limit on this
// axis" — resolution falls through workspace row -> default row -> the platform
// default held by download-service.
//
// Unlike pipeline quotas, the end of the chain is a cap, not unlimited: the
// bucket's egress is paid for whether or not anyone configured a row, and a
// single user pulling tens of terabytes through signed links is exactly what
// this exists to stop.
//
// An explicitly stored 0 is a real limit meaning "block downloads", distinct
// from nil. Carrying pointers through resolution is what preserves that.
type StorageNodeQuota struct {
	PK string `dynamodbav:"pk" json:"-"`
	SK string `dynamodbav:"sk" json:"-"`

	StorageNodeUuid string `dynamodbav:"storageNodeUuid" json:"storageNodeUuid"`

	// Scope is "default" | "workspace" — redundant with the sort key, kept for
	// legibility when reading rows directly.
	Scope       string `dynamodbav:"scope" json:"scope"`
	WorkspaceId string `dynamodbav:"workspaceId,omitempty" json:"workspaceId,omitempty"`

	// UserDailyBytes caps what one user may download from this node, in this
	// workspace, per UTC day.
	UserDailyBytes *int64 `dynamodbav:"userDailyBytes,omitempty" json:"userDailyBytes,omitempty"`

	// WorkspaceWeeklyBytes caps what a whole workspace may download from this
	// node per ISO week (Monday 00:00 UTC). It is what bounds the bill when
	// many users each stay under their daily cap.
	WorkspaceWeeklyBytes *int64 `dynamodbav:"workspaceWeeklyBytes,omitempty" json:"workspaceWeeklyBytes,omitempty"`

	Notes     string `dynamodbav:"notes,omitempty" json:"notes,omitempty"`
	UpdatedBy string `dynamodbav:"updatedBy,omitempty" json:"updatedBy,omitempty"`
	UpdatedAt string `dynamodbav:"updatedAt,omitempty" json:"updatedAt,omitempty"`
}

func (q StorageNodeQuota) GetKey() map[string]types.AttributeValue {
	pk, _ := attributevalue.Marshal(q.PK)
	sk, _ := attributevalue.Marshal(q.SK)
	return map[string]types.AttributeValue{"pk": pk, "sk": sk}
}

// IsEmpty reports whether the row sets no limit at all. A row that sets nothing
// is indistinguishable from an absent row during resolution, so callers can use
// this to reject a no-op write.
func (q StorageNodeQuota) IsEmpty() bool {
	return q.UserDailyBytes == nil && q.WorkspaceWeeklyBytes == nil
}
