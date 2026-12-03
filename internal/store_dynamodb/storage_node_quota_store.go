package store_dynamodb

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/pennsieve/account-service/internal/models"
)

// StorageNodeQuotaStore is the download byte policy for storage nodes. See
// models.StorageNodeQuota for the key layout and how download-service uses it.
type StorageNodeQuotaStore interface {
	// Put writes one policy row, replacing whatever was there.
	Put(ctx context.Context, quota models.StorageNodeQuota) error
	// Get reads one policy row by sort key. A missing row comes back as the
	// zero value with no error — absent policy is a valid state (inherit).
	Get(ctx context.Context, storageNodeUuid, sk string) (models.StorageNodeQuota, error)
	// ListForNode returns every policy row on the node in one query, which is
	// the default row plus every workspace's override.
	ListForNode(ctx context.Context, storageNodeUuid string) ([]models.StorageNodeQuota, error)
	// Delete removes one policy row. Deleting an absent row is not an error.
	Delete(ctx context.Context, storageNodeUuid, sk string) error
}

type StorageNodeQuotaDatabaseStore struct {
	DB        *dynamodb.Client
	TableName string
}

func NewStorageNodeQuotaStore(db *dynamodb.Client, tableName string) StorageNodeQuotaStore {
	return &StorageNodeQuotaDatabaseStore{DB: db, TableName: tableName}
}

func (s *StorageNodeQuotaDatabaseStore) Put(ctx context.Context, quota models.StorageNodeQuota) error {
	if quota.PK == "" || quota.SK == "" {
		return fmt.Errorf("storage node quota row requires pk and sk")
	}

	item, err := attributevalue.MarshalMap(quota)
	if err != nil {
		return fmt.Errorf("marshalling storage node quota %s/%s: %w", quota.PK, quota.SK, err)
	}

	if _, err := s.DB.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(s.TableName),
		Item:      item,
	}); err != nil {
		return fmt.Errorf("putting storage node quota %s/%s: %w", quota.PK, quota.SK, err)
	}
	return nil
}

func (s *StorageNodeQuotaDatabaseStore) Get(ctx context.Context, storageNodeUuid, sk string) (models.StorageNodeQuota, error) {
	resp, err := s.DB.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String(s.TableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: models.StorageNodeQuotaPK(storageNodeUuid)},
			"sk": &types.AttributeValueMemberS{Value: sk},
		},
		// An operator who has just tightened a cap expects the next read of it
		// to see the change.
		ConsistentRead: aws.Bool(true),
	})
	if err != nil {
		return models.StorageNodeQuota{}, fmt.Errorf("getting storage node quota %s/%s: %w", storageNodeUuid, sk, err)
	}
	if len(resp.Item) == 0 {
		return models.StorageNodeQuota{}, nil
	}

	var quota models.StorageNodeQuota
	if err := attributevalue.UnmarshalMap(resp.Item, &quota); err != nil {
		return models.StorageNodeQuota{}, fmt.Errorf("unmarshalling storage node quota %s/%s: %w", storageNodeUuid, sk, err)
	}
	return quota, nil
}

func (s *StorageNodeQuotaDatabaseStore) ListForNode(ctx context.Context, storageNodeUuid string) ([]models.StorageNodeQuota, error) {
	var out []models.StorageNodeQuota
	var startKey map[string]types.AttributeValue

	for {
		resp, err := s.DB.Query(ctx, &dynamodb.QueryInput{
			TableName:              aws.String(s.TableName),
			KeyConditionExpression: aws.String("pk = :pk AND begins_with(sk, :prefix)"),
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":pk":     &types.AttributeValueMemberS{Value: models.StorageNodeQuotaPK(storageNodeUuid)},
				":prefix": &types.AttributeValueMemberS{Value: models.StorageQuotaSKPrefix()},
			},
			ConsistentRead:    aws.Bool(true),
			ExclusiveStartKey: startKey,
		})
		if err != nil {
			return nil, fmt.Errorf("listing storage node quotas for %s: %w", storageNodeUuid, err)
		}

		var page []models.StorageNodeQuota
		if err := attributevalue.UnmarshalListOfMaps(resp.Items, &page); err != nil {
			return nil, fmt.Errorf("unmarshalling storage node quotas for %s: %w", storageNodeUuid, err)
		}
		out = append(out, page...)

		if resp.LastEvaluatedKey == nil || len(resp.LastEvaluatedKey) == 0 {
			break
		}
		startKey = resp.LastEvaluatedKey
	}

	return out, nil
}

func (s *StorageNodeQuotaDatabaseStore) Delete(ctx context.Context, storageNodeUuid, sk string) error {
	if _, err := s.DB.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(s.TableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: models.StorageNodeQuotaPK(storageNodeUuid)},
			"sk": &types.AttributeValueMemberS{Value: sk},
		},
	}); err != nil {
		return fmt.Errorf("deleting storage node quota %s/%s: %w", storageNodeUuid, sk, err)
	}
	return nil
}
