package albumstore

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// scanSegments is how many parallel scans GET /albums uses.
const scanSegments = 8

// DynamoStore keeps albums, photos and counters in separate tables, so listing
// albums never reads photo records. Photos are keyed by photo_id alone, which
// spreads writes evenly even when every upload targets one album.
type DynamoStore struct {
	Client                                  *dynamodb.Client
	AlbumsTable, PhotosTable, CountersTable string
}

func key(name, value string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{name: &types.AttributeValueMemberS{Value: value}}
}

func (d *DynamoStore) PutAlbum(ctx context.Context, a Album) (bool, error) {
	item, err := attributevalue.MarshalMap(a)
	if err != nil {
		return false, err
	}
	out, err := d.Client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName:    &d.AlbumsTable,
		Item:         item,
		ReturnValues: types.ReturnValueAllOld,
	})
	if err != nil {
		return false, err
	}
	return len(out.Attributes) == 0, nil
}

func (d *DynamoStore) GetAlbum(ctx context.Context, id string) (a Album, found bool, err error) {
	found, err = d.get(ctx, d.AlbumsTable, key("album_id", id), &a)
	return a, found, err
}

func (d *DynamoStore) get(ctx context.Context, table string, k map[string]types.AttributeValue, dst any) (bool, error) {
	out, err := d.Client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      &table,
		Key:            k,
		ConsistentRead: aws.Bool(true),
	})
	if err != nil || out.Item == nil {
		return false, err
	}
	return true, attributevalue.UnmarshalMap(out.Item, dst)
}

// ListAlbums scans every page of every segment.
func (d *DynamoStore) ListAlbums(ctx context.Context) ([]Album, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var segments [scanSegments][]Album
	var wg sync.WaitGroup
	for i := range segments {
		wg.Go(func() {
			pages := dynamodb.NewScanPaginator(d.Client, &dynamodb.ScanInput{
				TableName:      &d.AlbumsTable,
				ConsistentRead: aws.Bool(true),
				Segment:        aws.Int32(int32(i)),
				TotalSegments:  aws.Int32(scanSegments),
			})
			for pages.HasMorePages() {
				page, err := pages.NextPage(ctx)
				if err != nil {
					cancel(err)
					return
				}
				var albums []Album
				if err := attributevalue.UnmarshalListOfMaps(page.Items, &albums); err != nil {
					cancel(err)
					return
				}
				segments[i] = append(segments[i], albums...)
			}
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return slices.Concat(segments[:]...), nil
}

func (d *DynamoStore) NextSeq(ctx context.Context, albumID string) (int64, error) {
	out, err := d.Client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 &d.CountersTable,
		Key:                       key("album_id", albumID),
		UpdateExpression:          aws.String("ADD seq :one"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":one": &types.AttributeValueMemberN{Value: "1"}},
		ReturnValues:              types.ReturnValueUpdatedNew,
	})
	if err != nil {
		return 0, err
	}
	var seq int64
	return seq, attributevalue.Unmarshal(out.Attributes["seq"], &seq)
}

func (d *DynamoStore) PutPhoto(ctx context.Context, p Photo) error {
	item, err := attributevalue.MarshalMap(p)
	if err != nil {
		return err
	}
	_, err = d.Client.PutItem(ctx, &dynamodb.PutItemInput{TableName: &d.PhotosTable, Item: item})
	return err
}

func (d *DynamoStore) GetPhoto(ctx context.Context, albumID, photoID string) (p Photo, found bool, err error) {
	found, err = d.get(ctx, d.PhotosTable, key("photo_id", photoID), &p)
	if err != nil || !found || p.AlbumID != albumID {
		return Photo{}, false, err
	}
	return p, true, nil
}

func (d *DynamoStore) SetPhotoStatus(ctx context.Context, photoID, status string) (bool, error) {
	_, err := d.Client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 &d.PhotosTable,
		Key:                       key("photo_id", photoID),
		UpdateExpression:          aws.String("SET #s = :s"),
		ConditionExpression:       aws.String("attribute_exists(photo_id)"),
		ExpressionAttributeNames:  map[string]string{"#s": "status"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":s": &types.AttributeValueMemberS{Value: status}},
	})
	return conditional(err)
}

func (d *DynamoStore) DeletePhoto(ctx context.Context, albumID, photoID string) error {
	_, err := d.Client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName:                 &d.PhotosTable,
		Key:                       key("photo_id", photoID),
		ConditionExpression:       aws.String("album_id = :a"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":a": &types.AttributeValueMemberS{Value: albumID}},
	})
	_, err = conditional(err)
	return err
}

// conditional turns a failed condition check into ok=false.
func conditional(err error) (ok bool, _ error) {
	var failed *types.ConditionalCheckFailedException
	if errors.As(err, &failed) {
		return false, nil
	}
	return err == nil, err
}
