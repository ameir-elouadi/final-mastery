package albumstore

import (
	"context"
	"io"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// S3Blobs stores photos in a private bucket and serves them by presigned URL.
// A presigned URL stops returning 200 as soon as its object is deleted.
type S3Blobs struct {
	client   *s3.Client
	uploader *transfermanager.Client
	presign  *s3.PresignClient
	bucket   string
}

func NewS3Blobs(client *s3.Client, bucket string) *S3Blobs {
	return &S3Blobs{
		client: client,
		// At most about (Concurrency+1) x PartSizeBytes = 72 MB is buffered per
		// upload. Files smaller than one part go up as a single PutObject.
		uploader: transfermanager.New(client, func(o *transfermanager.Options) {
			o.PartSizeBytes = 8 << 20
			o.MultipartUploadThreshold = 8 << 20
			o.Concurrency = 8
			o.FailTimeout = 10 * time.Second // abort failed uploads even if ctx is cancelled
		}),
		presign: s3.NewPresignClient(client),
		bucket:  bucket,
	}
}

func (b *S3Blobs) Upload(ctx context.Context, key, contentType string, body io.Reader) error {
	_, err := b.uploader.UploadObject(ctx, &transfermanager.UploadObjectInput{
		Bucket: &b.bucket, Key: &key, ContentType: &contentType, Body: body,
	})
	return err
}

func (b *S3Blobs) Delete(ctx context.Context, key string) error {
	_, err := b.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &b.bucket, Key: &key})
	return err
}

func (b *S3Blobs) URL(ctx context.Context, key string, ttl time.Duration) (string, error) {
	req, err := b.presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &b.bucket, Key: &key},
		s3.WithPresignExpires(ttl))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}
